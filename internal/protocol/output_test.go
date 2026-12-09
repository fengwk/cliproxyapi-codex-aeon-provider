package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
)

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
			if format == "codex" {
				if !strings.HasPrefix(data, "data: ") {
					t.Fatal(data)
				}
				data = strings.TrimPrefix(data, "data: ")
			} else {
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
	if format == "codex" {
		if v["type"] != "response.completed" {
			t.Fatal(v)
		}
		v = obj(v["response"])
	}
	if v["id"] != "resp_test" || v["model"] != "codex-aeon/test" {
		t.Fatal(v)
	}
	if frames, err := r.Consume(aeon.Event{Kind: "done"}); err == nil || len(frames) != 0 {
		t.Fatal("duplicate terminal")
	}
	return v, stream
}
func entry(v any, i int) map[string]any { return obj(v.([]any)[i]) }

func TestResponseItems(t *testing.T) {
	for _, format := range []string{"codex", "openai-response"} {
		v, stream := replyFixture(t, format)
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
}
func TestReplyRejectsIncompleteAndOversize(t *testing.T) {
	r := NewReply("codex", "m", "resp")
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
