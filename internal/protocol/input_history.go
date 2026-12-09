package protocol

import (
	"encoding/json"
	"strings"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
)

func content(v any, kinds string) string {
	if s, ok := v.(string); ok {
		return s
	}
	var parts []string
	for _, p := range arr(v) {
		x := obj(p)
		allowedFields(x, "type text annotations")
		require(one(str(x["type"]), kinds))
		if v, ok := x["annotations"]; ok {
			require(x["type"] == "output_text" && len(arr(v)) == 0)
		}
		parts = append(parts, str(x["text"]))
	}
	return strings.Join(parts, "\n")
}

type turn struct {
	role, text, id, call string
	result               *aeon.ToolResult
}
type history struct {
	turns    []turn
	sys, dev []string
}

func (h *history) say(role, text string) { h.turns = append(h.turns, turn{role: role, text: text}) }
func identifier(v any) string {
	s := str(v)
	require(len(s) <= 256 && strings.TrimSpace(s) != "" && strings.TrimSpace(s) == s)
	return s
}
func (h *history) call(id, n, args any, encoded bool) {
	key, tool := identifier(id), name(n)
	var s string
	if encoded {
		s = str(args)
		obj(decode([]byte(s)))
	} else {
		raw, e := json.Marshal(obj(args))
		require(e == nil)
		s = string(raw)
	}
	h.turns = append(h.turns, turn{role: "Assistant", id: key, call: tool, text: "[Function Call " + tool + " (" + key + ")]: " + s})
}
func (h *history) result(id any, text string, failed bool) {
	key := identifier(id)
	label := "Result"
	if failed {
		label = "Error"
	}
	h.turns = append(h.turns, turn{role: "Tool", id: key, text: "[" + label + " " + key + "]: " + text, result: &aeon.ToolResult{ID: key, Text: text, Failed: failed}})
}
func (h *history) message(role any, s string) {
	switch role {
	case "system":
		h.sys = append(h.sys, s)
	case "developer":
		h.dev = append(h.dev, s)
	case "user":
		h.say("User", s)
	case "assistant":
		h.say("Assistant", s)
	default:
		require(false)
	}
}
func (h *history) response(v any) {
	if s, ok := v.(string); ok {
		h.say("User", s)
		return
	}
	x := obj(v)
	switch opt(x, "type") {
	case "function_call":
		allowedFields(x, "type id status call_id name arguments")
		historyMeta(x)
		h.call(x["call_id"], x["name"], x["arguments"], true)
	case "function_call_output":
		allowedFields(x, "type id status call_id output")
		historyMeta(x)
		h.result(x["call_id"], content(x["output"], "input_text text"), false)
	case "message", "":
		allowedFields(x, "type id status role content")
		historyMeta(x)
		h.message(x["role"], content(x["content"], "input_text output_text text"))
	default:
		require(false)
	}
}
func historyMeta(x object) {
	_ = opt(x, "id")
	if v, ok := x["status"]; ok {
		require(v == "completed")
	}
}
func (h *history) chat(x object) {
	switch x["role"] {
	case "tool":
		allowedFields(x, "role tool_call_id content")
		h.result(x["tool_call_id"], content(x["content"], "text"), false)
	case "assistant":
		allowedFields(x, "role content tool_calls")
		calls := x["tool_calls"]
		if x["content"] != nil {
			h.say("Assistant", content(x["content"], "text"))
		} else {
			require(len(arr(calls)) > 0)
		}
		if calls != nil {
			for _, v := range arr(calls) {
				c := obj(v)
				allowedFields(c, "id type function")
				require(c["type"] == "function")
				f := obj(c["function"])
				allowedFields(f, "name arguments")
				h.call(c["id"], f["name"], f["arguments"], true)
			}
		}
	default:
		allowedFields(x, "role content")
		h.message(x["role"], content(x["content"], "text"))
	}
}
func (h *history) claude(x object) {
	allowedFields(x, "role content")
	user := x["role"] == "user"
	require(user || x["role"] == "assistant")
	if s, ok := x["content"].(string); ok {
		h.message(x["role"], s)
		return
	}
	blocks := arr(x["content"])
	require(len(blocks) > 0)
	results := 0
	for _, v := range blocks {
		b := obj(v)
		switch b["type"] {
		case "text":
			allowedFields(b, "type text")
			h.message(x["role"], str(b["text"]))
		case "tool_use":
			require(!user)
			allowedFields(b, "type id name input")
			h.call(b["id"], b["name"], b["input"], false)
		case "tool_result":
			require(user)
			allowedFields(b, "type tool_use_id content is_error")
			failed := false
			if v, ok := b["is_error"]; ok {
				failed = flag(v)
			}
			s := ""
			if v, ok := b["content"]; ok {
				s = content(v, "text")
			}
			h.result(b["tool_use_id"], s, failed)
			results++
		default:
			require(false)
		}
	}
	// No native representation for extra user instructions attached to live results.
	require(results == 0 || results == len(blocks))
}
func (h *history) finish(r *aeon.Request) {
	if r.Instructions != "" {
		h.sys = append([]string{r.Instructions}, h.sys...)
	}
	r.Instructions = strings.Join(h.sys, "\n\n")
	r.DeveloperInstructions = strings.Join(h.dev, "\n\n")
	end := len(h.turns)
	require(end > 0)
	for end > 0 && h.turns[end-1].result != nil {
		end--
	}
	pending, seen, answered := map[string]bool{}, map[string]bool{}, map[string]bool{}
	user := false
	for i, t := range h.turns {
		switch {
		case t.call != "":
			require(!seen[t.id])
			pending[t.id] = true
			seen[t.id] = true
		case t.result != nil:
			require(!answered[t.id])
			answered[t.id] = true
			if !pending[t.id] {
				require(end == 0 && len(seen) == 0)
			} else {
				delete(pending, t.id)
			}
			if i < end {
				require(user)
			} else {
				r.Results = append(r.Results, *t.result)
			}
		default:
			require(len(pending) == 0)
			user = user || t.role == "User"
		}
	}
	if len(r.Results) > 0 {
		return
	}
	require(len(pending) == 0)
	lines := make([]string, 0, end)
	labeled := false
	for _, t := range h.turns {
		if t.role != "User" {
			labeled = true
		}
	}
	for _, t := range h.turns {
		s := t.text
		if labeled {
			s = t.role + ":\n" + s
		}
		lines = append(lines, s)
	}
	s := strings.Join(lines, "\n\n")
	require(strings.TrimSpace(s) != "")
	r.Input = []map[string]any{{"text": map[string]any{"text": s}}}
}
