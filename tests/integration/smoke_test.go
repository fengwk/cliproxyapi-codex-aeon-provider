//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (h host) post(t *testing.T, path, session string, p obj, stream bool) string {
	t.Helper()
	p["model"] = model
	p["stream"] = stream
	b, e := json.Marshal(p)
	check(t, e)
	status, ct, body, e := h.request(path, session, string(b))
	check(t, e)
	media := "application/json"
	if stream {
		media = "text/event-stream"
	}
	if status != 200 || !strings.HasPrefix(ct, media) {
		t.Fatalf("%s (stream=%t): HTTP %d, content-type %q; expected 200 %s", path, stream, status, ct, media)
	}
	return body
}

func has(t *testing.T, body string, markers ...string) {
	t.Helper()
	for _, m := range markers {
		if !strings.Contains(body, m) {
			t.Fatalf("response missing %q (%d bytes)", m, len(body))
		}
	}
}

func TestAeonSmoke(t *testing.T) {
	h := start(t, fakeAeon(t))
	h.models(t, false)
	// Ask the real manager for the native index (not a hash reimplemented in the test).
	status, _, listing, err := h.request("/v8/management/credentials?name=codex-source.json", "", "")
	check(t, err)
	var source struct {
		Files []struct {
			AuthIndex string `json:"auth_index"`
		}
	}
	if status != 200 || json.Unmarshal([]byte(listing), &source) != nil || len(source.Files) != 1 || source.Files[0].AuthIndex == "" {
		t.Fatalf("CPA did not publish the synthetic native Codex credential (HTTP %d)", status)
	}
	binding, err := json.Marshal(obj{"type": "codex-aeon", "codex_auth_index": source.Files[0].AuthIndex})
	check(t, err)
	tmp := filepath.Join(h.auth, "pending")
	check(t, os.WriteFile(tmp, binding, 0600))
	check(t, os.Rename(tmp, filepath.Join(h.auth, "aeon.json")))
	h.models(t, true)
	// Upgrading a v0.1.0 manual binding should offer the same record, not create a duplicate.
	selection, err := json.Marshal(obj{"source_index": source.Files[0].AuthIndex})
	check(t, err)
	status, _, existing, err := h.request(consoleAPI, "", string(selection))
	check(t, err)
	var reused struct {
		Name    string
		Created bool
	}
	check(t, json.Unmarshal([]byte(existing), &reused))
	if status != 200 || reused.Created || reused.Name != "aeon.json" {
		t.Fatal("console did not reuse the existing manual binding")
	}

	const path = "/v1/responses"
	// A Codex relay appends this hosted capability even when the caller did not send any tools.
	imageAd := obj{"type": "image_generation", "output_format": "png"}
	body := h.post(t, path, "smoke-tool", obj{"input": "use lookup", "tools": []obj{
		{"type": "function", "name": "lookup", "parameters": obj{"type": "object", "properties": obj{}}},
		imageAd,
	}}, true)
	has(t, body, "event: response.completed")
	// Use the public IDs returned by CPA, not upstream or plugin-internal IDs.
	var responseID, callID string
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var ev struct {
			Type     string
			Response struct {
				ID     string
				Output []struct {
					Type, Name string
					CallID     string `json:"call_id"`
				}
			}
		}
		if json.Unmarshal([]byte(data), &ev) != nil || ev.Type != "response.completed" {
			continue
		}
		responseID = ev.Response.ID
		for _, item := range ev.Response.Output {
			if item.Type == "function_call" && item.Name == "lookup" {
				callID = item.CallID
			}
		}
	}
	if responseID == "" || callID == "" {
		t.Fatal("completed Responses event lacks response ID or lookup call ID")
	}
	result := obj{"model": model, "previous_response_id": responseID, "tools": []obj{imageAd}, "input": []obj{{"type": "function_call_output", "call_id": callID, "output": "synthetic-result"}}}
	b, e := json.Marshal(result)
	check(t, e)
	status, _, _, e = h.request(path, "smoke-other", string(b))
	check(t, e)
	if status < 400 || status >= 500 {
		t.Fatalf("foreign session tool continuation: HTTP %d; expected rejection", status)
	}
	body = h.post(t, path, "smoke-tool", result, true)
	has(t, body, "event: response.output_text.delta", "smoke-resumed-after-result", "event: response.completed")

	for _, tc := range []struct {
		path string
		chat bool
	}{{"/v1/chat/completions", true}, {"/v1/messages", false}} {
		t.Run(tc.path, func(t *testing.T) {
			p := obj{"messages": []obj{{"role": "user", "content": "say hello"}}}
			if !tc.chat {
				p["max_tokens"] = 64
			}
			var wire struct {
				Object, Type string
				Choices      []struct{ Message struct{ Content string } }
				Content      []struct{ Text string }
			}
			check(t, json.Unmarshal([]byte(h.post(t, tc.path, "smoke-json", p, false)), &wire))
			if tc.chat {
				if wire.Object != "chat.completion" || len(wire.Choices) != 1 || wire.Choices[0].Message.Content != "smoke-text" {
					t.Fatal("expected Chat completion message")
				}
			} else if wire.Type != "message" || len(wire.Content) != 1 || wire.Content[0].Text != "smoke-text" {
				t.Fatal("expected Anthropic text block")
			}
			stream := h.post(t, tc.path, "smoke-stream", p, true)
			if tc.chat {
				has(t, stream, "data:", "chat.completion.chunk", "smoke-text", "data: [DONE]")
			} else {
				has(t, stream, "event: message_start", "event: content_block_delta", "smoke-text", "event: message_stop")
			}
		})
	}
	t.Run("Claude tool errors survive CPA conversion", func(t *testing.T) {
		const path = "/v1/messages"
		p := obj{"max_tokens": 64, "tools": []obj{{"name": "shell", "description": "A client-side fixture; do not execute anything", "input_schema": obj{"type": "object", "properties": obj{}}}}, "messages": []obj{{"role": "user", "content": "call lookup"}}}
		var message struct{ Content []obj }
		check(t, json.Unmarshal([]byte(h.post(t, path, "claude-tool", p, false)), &message))
		if len(message.Content) != 1 || message.Content[0]["type"] != "tool_use" || message.Content[0]["name"] != "shell" {
			t.Fatal("no native tool_use through CPA")
		}
		p["messages"] = []obj{{"role": "user", "content": "call lookup"}, {"role": "assistant", "content": message.Content}, {"role": "user", "content": []obj{{"type": "tool_result", "tool_use_id": message.Content[0]["id"], "is_error": true, "content": "synthetic-result"}}}}
		has(t, h.post(t, path, "claude-tool", p, false), "smoke-resumed-after-result")
	})
	t.Run("idle cloud thread is gone before admission", func(t *testing.T) {
		const first = "cloud-reclaims-thread"
		h.post(t, path, "idle-full", obj{"input": first}, false)
		history := []obj{{"role": "user", "content": first}, {"role": "assistant", "content": "smoke-text"}, {"role": "user", "content": "recover-after-idle"}}
		has(t, h.post(t, path, "idle-full", obj{"input": history}, false), "smoke-text")
		var parent struct{ ID string }
		check(t, json.Unmarshal([]byte(h.post(t, path, "idle-delta", obj{"input": first}, false)), &parent))
		b, _ := json.Marshal(obj{"model": model, "previous_response_id": parent.ID, "input": "delta-must-not-replay"})
		status, _, _, err := h.request(path, "idle-delta", string(b))
		check(t, err)
		if status != 409 {
			t.Fatalf("remote thread gone with delta only: HTTP %d, want 409", status)
		}
	})
	t.Run("restart retains the binding, not the response handle", func(t *testing.T) {
		const session = "pi-restart"
		var last struct{ ID string }
		check(t, json.Unmarshal([]byte(h.post(t, path, session, obj{"input": "original turn"}, false)), &last))
		if last.ID == "" {
			t.Fatal("missing response ID")
		}
		messages := func(next string) obj {
			return obj{"input": []obj{{"role": "user", "content": "original turn"}, {"role": "assistant", "content": "smoke-text"}, {"role": "user", "content": next}}}
		}
		// No parent ID: CPA session + exact text prefix should recover the original thread.
		check(t, json.Unmarshal([]byte(h.post(t, path, session, messages("warm-followup"), false)), &last))
		if last.ID == "" {
			t.Fatal("missing warm continuation id")
		}
		fresh := h.restart(t)
		fresh.models(t, true)
		// The mock cloud compares every registration against the first prefix,
		// including one from this new process using the same native credential.
		has(t, fresh.post(t, path, "post-restart-tools", obj{"input": "use lookup", "tools": []obj{{"type": "function", "name": "lookup", "parameters": obj{"type": "object", "properties": obj{}}}}}, false), "function_call", "lookup")
		body, _ := json.Marshal(obj{"model": model, "input": "next", "previous_response_id": last.ID})
		status, _, _, err := fresh.request(path, session, string(body))
		check(t, err)
		if status != 400 {
			t.Fatalf("stale response handle after restart: HTTP %d", status)
		}
		has(t, fresh.post(t, path, session, messages("cold-followup"), false), "smoke-text")
	})
}
