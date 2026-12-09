// Package protocol translates between native client messages and Aeon events.
package protocol

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/google/uuid"
)

type fields map[string]any

const maxReplyBytes = 8 << 20
const maxReplyItems = 4096

type replyItem struct {
	kind, id string
	text     strings.Builder
	call     aeon.Call
}

// Reply collects one admitted turn. Feed events serially through done.
type Reply struct {
	format, model, id       string
	created                 int64
	items                   []*replyItem
	usage                   aeon.Usage
	hasUsage, started, done bool
	size, seq               int
}

func NewReply(format, publicModel, responseID string) *Reply {
	if responseID == "" {
		responseID = "resp_" + uuid.NewString()
	}
	return &Reply{format: format, model: publicModel, id: responseID, created: time.Now().Unix()}
}
func replyError() error { return aeon.Fail(502, "invalid_reply", "Invalid upstream reply") }

// Consume produces Responses events, named for direct SSE or data-only for CPA Codex translators.
func (r *Reply) Consume(e aeon.Event) ([][]byte, error) {
	if r.done || (!r.started && e.Kind != "start") || (r.started && e.Kind == "start") {
		return nil, replyError()
	}
	if r.format != "openai-response" && r.format != "codex" {
		return nil, replyError()
	}
	var frames [][]byte
	var encodeErr error
	emit := func(name string, v fields) {
		v["type"] = name
		v["sequence_number"] = r.seq
		r.seq++
		b, err := json.Marshal(v)
		if err != nil {
			encodeErr = replyError()
			return
		}
		prefix := "data: "
		if r.format == "openai-response" {
			prefix = "event: " + name + "\n" + prefix
		}
		frames = append(frames, append(append([]byte(prefix), b...), '\n', '\n'))
	}
	switch e.Kind {
	case "start":
		r.started = true
		for _, name := range []string{"response.created", "response.in_progress"} {
			emit(name, fields{"response": r.response(false)})
		}
	case "usage":
		u := e.Usage
		if u.Input < 0 || u.Output < 0 || u.Cached < 0 || u.Cached > u.Input || u.Reasoning < 0 || u.Reasoning > u.Output || u.Input > math.MaxInt64-u.Output {
			return nil, replyError()
		}
		r.usage = u
		r.hasUsage = true
	case "text", "summary", "tool":
		n := len(r.items)
		if e.Kind != "tool" {
			e.Call = aeon.Call{}
			if e.Text == "" {
				return nil, nil
			}
		}
		newItem := n == 0 || r.items[n-1].kind != e.Kind || e.Kind == "tool"
		if newItem && n >= maxReplyItems {
			return nil, replyError()
		}
		size := len(e.Text)
		if e.Kind == "tool" {
			if e.Call.Name == "" {
				return nil, replyError()
			}
			if e.Call.Arguments == "" {
				e.Call.Arguments = "{}"
			}
			size = len(e.Call.Name) + len(e.Call.ID) + len(e.Call.Arguments)
		}
		if size > maxReplyBytes-r.size {
			return nil, replyError()
		}
		if e.Kind == "tool" {
			args := strings.TrimSpace(e.Call.Arguments)
			if args == "" || args[0] != '{' || !json.Valid([]byte(args)) {
				return nil, replyError()
			}
			// CPA shortens/sanitizes Codex tool IDs for clients. Never expose an ID
			// that cannot route back to the parked Aeon call unchanged.
			if r.format == "codex" && !namePattern.MatchString(e.Call.ID) {
				return nil, replyError()
			}
			if e.Call.ID == "" {
				e.Call.ID = "call_" + uuid.NewString()
			}
		}
		r.size += size
		if newItem {
			if n > 0 && r.items[n-1].kind != "tool" {
				r.closeItem(n-1, emit)
			}
			prefix := map[string]string{"summary": "rs_", "tool": "fc_", "text": "msg_"}[e.Kind]
			it := &replyItem{kind: e.Kind, id: prefix + uuid.NewString(), call: aeon.Call{ID: strings.Clone(e.Call.ID), Name: strings.Clone(e.Call.Name), Arguments: strings.Clone(e.Call.Arguments)}}
			r.items = append(r.items, it)
			r.openItem(n, emit)
		}
		i := len(r.items) - 1
		it := r.items[i]
		if e.Kind != "tool" {
			it.text.WriteString(e.Text)
		}
		r.delta(i, e.Text, emit)
		if e.Kind == "tool" {
			r.closeItem(i, emit)
		}
	case "done":
		if n := len(r.items); n > 0 && r.items[n-1].kind != "tool" {
			r.closeItem(n-1, emit)
		}
		r.done = true
		emit("response.completed", fields{"response": r.response(true)})
	default:
		return nil, replyError()
	}
	if encodeErr != nil {
		return nil, encodeErr
	}
	return frames, nil
}

func (r *Reply) JSON() ([]byte, error) {
	if !r.done {
		return nil, replyError()
	}
	v := r.response(true)
	if r.format == "codex" {
		v = fields{"type": "response.completed", "response": v}
	}
	return json.Marshal(v)
}
func (r *Reply) usageFields() fields {
	u := r.usage
	return fields{"input_tokens": u.Input, "output_tokens": u.Output, "total_tokens": u.Input + u.Output, "input_tokens_details": fields{"cached_tokens": u.Cached}, "output_tokens_details": fields{"reasoning_tokens": u.Reasoning}}
}
