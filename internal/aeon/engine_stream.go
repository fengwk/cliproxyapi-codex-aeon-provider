package aeon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"hash"
	"io"
	"strconv"
	"time"

	"github.com/google/uuid"
)

type params struct {
	ThreadID, TurnID, ItemID, Delta, Tool, Namespace string
	Item                                             struct{ AgentMessage *struct{ ID, Text string } }
	Arguments                                        json.RawMessage
	Turn                                             struct {
		ID, Status string
		Error      json.RawMessage
	}
	TokenUsage struct{ Last map[string]json.Number }
}
type frame struct {
	Error  json.RawMessage
	Result struct {
		ServerRequest map[string]struct {
			ID     json.RawMessage
			Params params
		}
		Notification map[string]struct{ Params json.RawMessage }
	}
}

func requestID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		if _, err := n.Int64(); err == nil {
			return n.String()
		}
	}
	var wrapped struct {
		String  string
		Integer json.Number
	}
	if json.Unmarshal(raw, &wrapped) == nil {
		if wrapped.String != "" {
			return wrapped.String
		}
		if _, err := wrapped.Integer.Int64(); err == nil {
			return wrapped.Integer.String()
		}
	}
	return ""
}
func counts(last map[string]json.Number) (Usage, error) {
	var u Usage
	for key, dst := range map[string]*int64{"inputTokens": &u.Input, "cachedInputTokens": &u.Cached, "outputTokens": &u.Output, "reasoningOutputTokens": &u.Reasoning} {
		if n, ok := last[key]; ok {
			v, e := strconv.ParseInt(n.String(), 10, 64)
			if e != nil || v < 0 {
				return Usage{}, protocol()
			}
			*dst = v
		}
	}
	return u, nil
}

type deliveredText struct {
	bytes  int
	digest hash.Hash
	done   bool
}

// A completed message can be the only text event. If deltas preceded it, send
// just the verified missing suffix; do not concatenate the whole answer twice.
func remainingText(items map[string]*deliveredText, id, s string, final bool) (string, error) {
	if len(id) > 1024 {
		return "", protocol()
	}
	item := items[id]
	if item == nil && final && id != "" && len(items) == 1 {
		item = items[""]
	}
	if item == nil {
		if len(items) >= 4096 {
			return "", protocol()
		}
		item = &deliveredText{digest: sha256.New()}
		items[id] = item
	}
	if final {
		if len(s) < item.bytes {
			return "", protocol()
		}
		sum := sha256.Sum256([]byte(s[:item.bytes]))
		if !bytes.Equal(sum[:], item.digest.Sum(nil)) {
			return "", protocol()
		}
		s = s[item.bytes:]
	}
	if item.done && s != "" {
		return "", protocol()
	}
	item.bytes += len(s)
	io.WriteString(item.digest, s)
	item.done = final
	return s, nil
}

func (c *chain) frame(line []byte, completed *bool, texts map[string]*deliveredText, emit func(Event) error, decline func(string) error) error {
	var f frame
	if json.Unmarshal(line, &f) != nil {
		return protocol()
	}
	if err := RPCError(f.Error); err != nil {
		return err
	}
	for key, tc := range f.Result.ServerRequest {
		p := tc.Params
		if p.ThreadID != "" && p.ThreadID != c.thread || p.TurnID != "" && p.TurnID != c.turn {
			continue
		}
		id := requestID(tc.ID)
		if !validID(id) {
			return protocol()
		}
		if key != "itemToolCall" {
			if c.declined[id] {
				continue
			}
			if len(c.declined) >= maxCalls {
				return protocol()
			}
			if c.declined == nil {
				c.declined = map[string]bool{}
			}
			c.declined[id] = true
			if err := decline(id); err != nil {
				return err
			}
			continue
		}
		clientName, registered := c.tools.client[p.Tool]
		if p.TurnID != c.turn || p.Namespace != "" || !registered {
			return protocol()
		}
		if c.answered[id] {
			continue
		}
		dup := false
		for _, prior := range c.pending {
			if prior == id {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if *completed || len(c.pending)+len(c.answered) >= maxCalls {
			return protocol()
		}
		args := string(p.Arguments)
		if len(args) > 0 && args[0] == '"' {
			if json.Unmarshal(p.Arguments, &args) != nil {
				return protocol()
			}
		}
		if len(args) == 0 {
			args = "{}"
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
			return protocol()
		}
		public := "call_" + uuid.NewString()
		c.pending[public] = id
		if err := emit(Event{Kind: "tool", Call: Call{public, clientName, args}}); err != nil {
			return err
		}
	}
	for key, n := range f.Result.Notification {
		switch key {
		case "error", "turnCompleted", "itemAgentMessageDelta", "itemCompleted", "itemReasoningSummaryTextDelta", "threadTokenUsageUpdated":
		default:
			continue
		}
		var p params
		if json.Unmarshal(n.Params, &p) != nil {
			return protocol()
		}
		if p.ThreadID != "" && p.ThreadID != c.thread || p.TurnID != "" && p.TurnID != c.turn || p.Turn.ID != "" && p.Turn.ID != c.turn {
			continue
		}
		switch key {
		case "error":
			return protocol()
		case "turnCompleted":
			if p.Turn.ID != c.turn || p.Turn.Status != "TURN_STATUS_COMPLETED" || len(p.Turn.Error) > 0 && string(p.Turn.Error) != "null" || len(c.pending) > 0 {
				return protocol()
			}
			*completed = true
		default:
			// Usage projections may carry just threadId, unlike item deltas.
			if p.TurnID != c.turn && !(key == "threadTokenUsageUpdated" && p.ThreadID == c.thread && p.TurnID == "") {
				continue
			}
			var ev Event
			if key == "threadTokenUsageUpdated" {
				if p.TokenUsage.Last == nil {
					continue
				}
				u, err := counts(p.TokenUsage.Last)
				if err != nil {
					return err
				}
				ev = Event{Kind: "usage", Usage: u}
			} else {
				if key == "itemCompleted" && p.Item.AgentMessage == nil {
					continue
				}
				if *completed {
					return protocol()
				}
				if key == "itemAgentMessageDelta" || key == "itemCompleted" {
					id, s := p.ItemID, p.Delta
					if key == "itemCompleted" {
						id, s = p.Item.AgentMessage.ID, p.Item.AgentMessage.Text
					}
					if s == "" {
						continue
					}
					var err error
					p.Delta, err = remainingText(texts, id, s, key == "itemCompleted")
					if err != nil {
						return err
					}
				}
				if p.Delta == "" {
					continue
				}
				ev = Event{Kind: "text", Text: p.Delta}
				if key == "itemReasoningSummaryTextDelta" {
					ev.Kind = "summary"
				}
			}
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
	return nil
}

// Attach can remain open both after completion and while awaiting tool results.
// Drain briefly for parallel calls / trailing errors; never wait for remote EOF.
func pumpTurn(ctx context.Context, cancel context.CancelFunc, body io.Reader, closeBody func(), c *chain, emit func(Event) error, decline func(string) error) error {
	type packet struct {
		line []byte
		err  error
	}
	ch := make(chan packet)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		defer close(ch)
		scan := bufio.NewScanner(body)
		scan.Buffer(make([]byte, 4096), 4<<20)
		for scan.Scan() {
			if len(scan.Bytes()) == 0 {
				continue
			}
			select {
			case ch <- packet{line: append([]byte(nil), scan.Bytes()...)}:
			case <-ctx.Done():
				return
			}
		}
		if err := scan.Err(); err != nil {
			select {
			case ch <- packet{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	defer func() { cancel(); closeBody(); <-joined }()
	var deadline <-chan time.Time
	complete := false
	texts := map[string]*deliveredText{}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return nil
		case pkt, ok := <-ch:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if complete || len(c.pending) > 0 {
					return nil
				}
				return protocol()
			}
			if pkt.err != nil {
				return protocol()
			}
			if err := c.frame(pkt.line, &complete, texts, emit, decline); err != nil {
				return err
			}
			if deadline == nil && (complete || len(c.pending) > 0) {
				timer := time.NewTimer(150 * time.Millisecond)
				defer timer.Stop()
				deadline = timer.C
			}
		}
	}
}
