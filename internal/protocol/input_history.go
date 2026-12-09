package protocol

import (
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
	resultFlags map[string]bool
	turns       []turn
	sys, dev    []string
}

func (h *history) say(role, text string) { h.turns = append(h.turns, turn{role: role, text: text}) }
func identifier(v any) string {
	s := str(v)
	require(len(s) <= 256 && strings.TrimSpace(s) != "" && strings.TrimSpace(s) == s)
	return s
}
func (h *history) call(id, n, args any) {
	key, tool := identifier(id), name(n)
	s := str(args)
	obj(decode([]byte(s)))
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
	case "reasoning":
		allowedFields(x, "type id status summary content encrypted_content")
		require(x["content"] == nil && (x["encrypted_content"] == nil || x["encrypted_content"] == ""))
		historyMeta(x)
		// Public summaries can accompany replayed assistant output; they aren't instructions.
		for _, p := range arr(x["summary"]) {
			q := obj(p)
			allowedFields(q, "type text")
			require(q["type"] == "summary_text")
			str(q["text"])
		}

	case "function_call":
		allowedFields(x, "type id status call_id name arguments")
		historyMeta(x)
		h.call(x["call_id"], x["name"], x["arguments"])
	case "function_call_output":
		allowedFields(x, "type id status call_id output")
		historyMeta(x)
		id := identifier(x["call_id"])
		failed := false
		if h.resultFlags != nil {
			var found bool
			failed, found = h.resultFlags[id]
			require(found)
			delete(h.resultFlags, id)
		}
		h.result(id, content(x["output"], "input_text text"), failed)
	case "message", "":
		allowedFields(x, "type id status role content phase")
		if phase, ok := x["phase"]; ok {
			require(x["role"] == "assistant" && one(str(phase), "commentary final_answer"))
		}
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
	// AddUserMessage accepts user input, not an array of historical role turns.
	// Keep a role-aware digest so that a matching cloud thread needs only the delta.
	labeled, plain := false, true
	var history aeon.TextHistory
	for i, t := range h.turns {
		if t.role != "User" {
			labeled = true
		}
		if t.result != nil || t.call != "" {
			plain = false
		}
		if plain {
			if i == end-1 && t.role == "User" {
				history.Prefix = history.Full
				history.HasPrefix = i > 0 && h.turns[i-1].role == "Assistant"
				history.Delta = t.text
			}
			history.Full = aeon.AppendTextTurn(history.Full, t.role, t.text)
		}
	}
	r.HasRoleHistory = labeled
	// With an explicit handle the client must send only new input, not repeat old turns.
	require(r.PreviousID == "" || !labeled)
	if plain && h.turns[end-1].role == "User" {
		r.TextHistory = &history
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
