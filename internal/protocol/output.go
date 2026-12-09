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
	size, tools, seq        int
}

func NewReply(format, publicModel, responseID string) *Reply {
	if responseID == "" {
		responseID = "resp_" + uuid.NewString()
	}
	return &Reply{format: format, model: publicModel, id: responseID, created: time.Now().Unix()}
}
func replyError() error { return aeon.Fail(502, "invalid_reply", "Invalid upstream reply") }

// Consume emits CPA executor chunks, not necessarily HTTP frames: the Chat
// handler wraps JSON and appends [DONE]; the other handlers write named SSE.
func (r *Reply) Consume(e aeon.Event) ([][]byte, error) {
	if r.done || (!r.started && e.Kind != "start") || (r.started && e.Kind == "start") {
		return nil, replyError()
	}
	if r.format != "openai-response" && r.format != "openai" && r.format != "claude" {
		return nil, replyError()
	}
	var frames [][]byte
	var encodeErr error
	// Only JSON-compatible internal values and validated RawMessages reach this encoder.
	emit := func(name string, v fields) {
		if name != "" {
			v["type"] = name
		}
		if r.format == "openai-response" {
			v["sequence_number"] = r.seq
			r.seq++
		}
		b, err := json.Marshal(v)
		if err != nil {
			encodeErr = replyError()
			return
		}
		if name != "" {
			frame := append([]byte("event: "+name+"\ndata: "), b...)
			b = append(frame, '\n', '\n')
		}
		frames = append(frames, b)
	}
	switch e.Kind {
	case "start":
		r.started = true
		switch r.format {
		case "openai-response":
			for _, name := range []string{"response.created", "response.in_progress"} {
				emit(name, fields{"response": r.response(false)})
			}
		case "openai":
			emit("", r.chatChunk(fields{"role": "assistant", "content": ""}, nil))
		case "claude":
			emit("message_start", fields{"message": r.claudeMessage(false)})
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
			r.tools++
		}
	case "done":
		if n := len(r.items); n > 0 && r.items[n-1].kind != "tool" {
			r.closeItem(n-1, emit)
		}
		r.done = true
		switch r.format {
		case "openai-response":
			emit("response.completed", fields{"response": r.response(true)})
		case "openai":
			emit("", r.chatChunk(fields{}, r.stopReason()))
			if r.hasUsage {
				c := r.chatBase("chat.completion.chunk")
				c["choices"] = []any{}
				c["usage"] = r.usageFields()
				emit("", c)
			}
		case "claude":
			v := fields{"delta": fields{"stop_reason": r.stopReason(), "stop_sequence": nil}, "usage": fields{}}
			if r.hasUsage {
				v["usage"] = r.usageFields()
			}
			emit("message_delta", v)
			emit("message_stop", fields{})
		}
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
	switch r.format {
	case "openai-response":
		return json.Marshal(r.response(true))
	case "claude":
		return json.Marshal(r.claudeMessage(true))
	default:
		return json.Marshal(r.chatCompletion())
	}
}
func (r *Reply) usageFields() fields {
	u := r.usage
	switch r.format {
	case "openai":
		return fields{"prompt_tokens": u.Input, "completion_tokens": u.Output, "total_tokens": u.Input + u.Output, "prompt_tokens_details": fields{"cached_tokens": u.Cached}, "completion_tokens_details": fields{"reasoning_tokens": u.Reasoning}}
	case "claude":
		return fields{"input_tokens": u.Input - u.Cached, "cache_read_input_tokens": u.Cached, "output_tokens": u.Output}
	default:
		return fields{"input_tokens": u.Input, "output_tokens": u.Output, "total_tokens": u.Input + u.Output, "input_tokens_details": fields{"cached_tokens": u.Cached}, "output_tokens_details": fields{"reasoning_tokens": u.Reasoning}}
	}
}
func (r *Reply) stopReason() string {
	if r.format == "claude" {
		if r.tools > 0 {
			return "tool_use"
		}
		return "end_turn"
	}
	if r.tools > 0 {
		return "tool_calls"
	}
	return "stop"
}

func (r *Reply) chatBase(object string) fields {
	return fields{"id": r.id, "object": object, "created": r.created, "model": r.model}
}
func (r *Reply) chatChunk(delta fields, finish any) fields {
	v := r.chatBase("chat.completion.chunk")
	v["choices"] = []fields{{"index": 0, "delta": delta, "finish_reason": finish}}
	return v
}
func chatCall(c aeon.Call) fields {
	return fields{"type": "function", "id": c.ID, "function": fields{"name": c.Name, "arguments": c.Arguments}}
}
func (r *Reply) chatCompletion() fields {
	var text, summary strings.Builder
	var calls []fields
	for _, it := range r.items {
		switch it.kind {
		case "text":
			text.WriteString(it.text.String())
		case "summary":
			summary.WriteString(it.text.String())
		case "tool":
			calls = append(calls, chatCall(it.call))
		}
	}
	msg := fields{"role": "assistant", "content": text.String()}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
		if text.Len() == 0 {
			msg["content"] = nil
		}
	}
	if summary.Len() > 0 {
		msg["reasoning_content"] = summary.String()
	}
	v := r.chatBase("chat.completion")
	v["choices"] = []fields{{"index": 0, "message": msg, "finish_reason": r.stopReason()}}
	if r.hasUsage {
		v["usage"] = r.usageFields()
	}
	return v
}
func (it *replyItem) claudeBlock(full bool) fields {
	s := ""
	if full {
		s = it.text.String()
	}
	switch it.kind {
	case "summary":
		return fields{"type": "thinking", "thinking": s}
	case "tool":
		var input any = fields{}
		if full {
			input = json.RawMessage(it.call.Arguments)
		}
		return fields{"type": "tool_use", "id": it.call.ID, "name": it.call.Name, "input": input}
	default:
		return fields{"type": "text", "text": s}
	}
}
func (r *Reply) claudeMessage(full bool) fields {
	blocks := make([]fields, 0, len(r.items))
	v := fields{"id": r.id, "type": "message", "role": "assistant", "model": r.model, "stop_reason": nil, "stop_sequence": nil}
	if full {
		for _, it := range r.items {
			blocks = append(blocks, it.claudeBlock(true))
		}
		v["stop_reason"] = r.stopReason()
	}
	v["content"] = blocks
	// Clients merge later usage into message_start. Leave unknown counters absent.
	v["usage"] = fields{}
	if r.hasUsage {
		v["usage"] = r.usageFields()
	}
	return v
}
