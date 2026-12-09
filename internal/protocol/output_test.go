package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
)

// Decode exactly the payload accepted by each CPA handler: Chat adds its own
// data prefix and [DONE]; the Responses and Claude handlers accept named SSE.
func replyFixture(t *testing.T, format string) (map[string]any, []map[string]any) {
	t.Helper()
	r := NewReply(format, "codex-aeon/test", "resp_test")
	var stream []map[string]any
	for _, event := range []aeon.Event{{Kind: "start"}, {Kind: "summary", Text: "public summary"}, {Kind: "text", Text: "hi"}, {Kind: "text", Text: "!"}, {Kind: "tool", Call: aeon.Call{ID: "call_x", Name: "lookup", Arguments: `{"n":1}`}}, {Kind: "usage", Usage: aeon.Usage{Input: 10, Cached: 3, Output: 4, Reasoning: 2}}, {Kind: "done"}} {
		frames, err := r.Consume(event)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			data := string(frame)
			name := ""
			if format != "openai" {
				header, body, ok := strings.Cut(data, "\ndata: ")
				if !ok || !strings.HasPrefix(header, "event: ") || !strings.HasSuffix(body, "\n\n") {
					t.Fatalf("bad SSE: %q", frame)
				}
				name = strings.TrimPrefix(header, "event: ")
				data = body
			}
			var v map[string]any
			if err := json.Unmarshal([]byte(data), &v); err != nil {
				t.Fatal(err)
			}
			if name != "" && name != v["type"] {
				t.Fatalf("wrong event type: %s", data)
			}
			stream = append(stream, v)
		}
	}
	b, err := r.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v["id"] != "resp_test" || v["model"] != "codex-aeon/test" {
		t.Fatal(v)
	}
	if frames, err := r.Consume(aeon.Event{Kind: "done"}); err == nil || len(frames) != 0 {
		t.Fatal("duplicate terminal")
	}
	return v, stream
}
func obj(v any) map[string]any          { return v.(map[string]any) }
func entry(v any, i int) map[string]any { return obj(v.([]any)[i]) }

func TestResponseItems(t *testing.T) {
	v, stream := replyFixture(t, "openai-response")
	var done []any
	for i, f := range stream {
		if f["sequence_number"] != float64(i) {
			t.Fatal(f)
		}
		switch f["type"] {
		case "response.output_item.done":
			if f["output_index"] != float64(len(done)) {
				t.Fatal(f)
			}
			done = append(done, f["item"])
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			if f["output_index"] != float64(2) || f["item_id"] != entry(v["output"], 2)["id"] {
				t.Fatal(f)
			}
		}
	}
	call := entry(v["output"], 2)
	if !reflect.DeepEqual(done, v["output"]) || entry(done, 0)["type"] != "reasoning" || entry(entry(done, 1)["content"], 0)["text"] != "hi!" || call["type"] != "function_call" || call["call_id"] != "call_x" || call["name"] != "lookup" || call["arguments"] != `{"n":1}` {
		t.Fatal(done)
	}
	last := stream[len(stream)-1]
	if last["type"] != "response.completed" || !reflect.DeepEqual(last["response"], v) || obj(obj(v["usage"])["input_tokens_details"])["cached_tokens"] != 3.0 {
		t.Fatal(last)
	}
}
func TestChatFinishAndUsage(t *testing.T) {
	v, s := replyFixture(t, "openai")
	choice := entry(v["choices"], 0)
	msg := obj(choice["message"])
	call := entry(msg["tool_calls"], 0)
	if choice["finish_reason"] != "tool_calls" || msg["content"] != "hi!" || call["id"] != "call_x" || obj(call["function"])["arguments"] != `{"n":1}` {
		t.Fatal(choice)
	}
	finish := entry(s[len(s)-2]["choices"], 0)
	last := s[len(s)-1]
	if finish["finish_reason"] != "tool_calls" || len(last["choices"].([]any)) != 0 || !reflect.DeepEqual(last["usage"], v["usage"]) || obj(v["usage"])["total_tokens"] != 14.0 {
		t.Fatal(finish, last)
	}
}
func TestClaudeBlocksAndUsage(t *testing.T) {
	v, s := replyFixture(t, "claude")
	call := entry(v["content"], 2)
	usage := obj(v["usage"])
	if call["type"] != "tool_use" || call["id"] != "call_x" || obj(call["input"])["n"] != 1.0 || usage["input_tokens"] != 7.0 || usage["cache_read_input_tokens"] != 3.0 {
		t.Fatal(v)
	}
	var closed int
	for _, f := range s {
		if f["type"] == "content_block_stop" {
			if f["index"] != float64(closed) {
				t.Fatal(f)
			}
			closed++
		}
	}
	delta := s[len(s)-2]
	if closed != 3 || obj(delta["delta"])["stop_reason"] != "tool_use" || !reflect.DeepEqual(delta["usage"], usage) || s[len(s)-1]["type"] != "message_stop" {
		t.Fatal(s)
	}
}
func TestReplyRejectsIncompleteAndOversize(t *testing.T) {
	r := NewReply("openai", "m", "resp")
	if _, err := r.JSON(); err == nil {
		t.Fatal("premature completion")
	}
	if _, err := r.Consume(aeon.Event{Kind: "start"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Consume(aeon.Event{Kind: "text", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Consume(aeon.Event{Kind: "text", Text: strings.Repeat("x", maxReplyBytes)}); err == nil {
		t.Fatal("unbounded accumulation")
	}
}
