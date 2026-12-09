//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type obj = map[string]any

// Representative of Pi edit, LSP and goal tool declarations. Optional
// properties keep {} a valid argument for the synthetic tool invocation.
func lookupSchema() obj {
	return obj{"type": "object", "properties": obj{
		"terms":  obj{"type": "array", "minItems": float64(1), "items": obj{"type": "string", "minLength": float64(1)}},
		"line":   obj{"type": "integer", "minimum": float64(1)},
		"budget": obj{"type": "number", "exclusiveMinimum": float64(0)},
	}}
}

const native = "smoke-discovered"
const model = "codex-aeon/" + native
const service = "/oaiproto.codex_app_server_backend."

type thread struct {
	tool            string
	firstInput      string
	resumed         bool
	attaches        int
	added, answered chan struct{}
}

func fakeAeon(t *testing.T) string {
	var mu sync.Mutex
	threads := map[string]*thread{}
	missingAttaches := 0
	var firstToolPrefix string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			Method  string
			Request obj
		}
		if r.Method != "POST" || r.URL.Path != "/grpc" || r.Header.Get("Authorization") != "Bearer test-synthetic" || r.Header.Get("ChatGPT-Account-Id") != "smoke-account" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rpc) != nil {
			t.Error("invalid Aeon RPC envelope, route or synthetic credential")
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		q := rpc.Request
		tid, _ := q["threadId"].(string)
		th := threads[tid]
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		switch rpc.Method {
		case service + "DiscoveryService/ListModels":
			enc.Encode(obj{"data": obj{"values": []obj{{"id": native, "model": native, "displayName": "Smoke model"}}}})
		case service + "DiscoveryService/ReadAccountRateLimits":
			enc.Encode(obj{"rateLimits": obj{"planType": "test", "primary": obj{"usedPercent": 0}}})
		case service + "ThreadService/Prewarm":
			tid = fmt.Sprintf("thread-%d", len(threads)+1)
			tools, _ := q["dynamicTools"].(map[string]any)
			values, _ := tools["values"].([]any)
			tool := ""
			if len(values) > 0 {
				first, _ := values[0].(map[string]any)
				fn, _ := first["function"].(map[string]any)
				tool, _ = fn["name"].(string)
				prefix, original, ok := strings.Cut(tool, "__")
				if !ok || len(prefix) != 5 || strings.Trim(prefix, "abcdefghijklmnopqrstuvwxyz234567") != "" || (original != "lookup" && original != "shell") {
					t.Error("invalid wire tool alias")
				}
				if firstToolPrefix != "" && prefix != firstToolPrefix {
					t.Error("tool prefix changed between threads")
				}
				firstToolPrefix = prefix
				if original == "lookup" && !reflect.DeepEqual(fn["inputSchema"], lookupSchema()) {
					t.Error("Pi tool parameter constraints did not reach cloud Prewarm unchanged")
				}
				if original == "shell" && (fn["description"] != "A client-side fixture; do not execute anything" || !reflect.DeepEqual(fn["inputSchema"], obj{"type": "object", "properties": obj{}})) {
					t.Error("tool description or schema changed")
				}
			}
			threads[tid] = &thread{tool: tool, added: make(chan struct{}), answered: make(chan struct{})}
			enc.Encode(obj{"thread": obj{"id": tid, "model": native}})
		default:
			if th == nil {
				t.Errorf("%s did not address an existing thread", rpc.Method)
				w.WriteHeader(404)
				return
			}
			switch rpc.Method {
			case service + "ThreadService/Resume":
				if th.tool != "" {
					t.Error("tool continuations must answer the parked request, not start a new turn")
				}
				th.resumed = true
				th.added = make(chan struct{})
				enc.Encode(obj{})
			case service + "ThreadService/AddUserMessage":
				in, _ := q["input"].(map[string]any)
				values, _ := in["values"].([]any)
				if len(values) != 1 {
					t.Error("expected one Aeon user input")
					w.WriteHeader(400)
					return
				}
				item, _ := values[0].(map[string]any)
				part, _ := item["text"].(map[string]any)
				s, _ := part["text"].(string)
				if strings.Contains(s, "warm-followup") && (!th.resumed || th.firstInput != "original turn" || s != "warm-followup") {
					t.Error("full Pi-style history did not resume the original thread with just the delta")
				}
				if strings.Contains(s, "cold-followup") && (th.resumed || s != "User:\noriginal turn\n\nAssistant:\nsmoke-text\n\nUser:\ncold-followup") {
					t.Error("cold replay did not start a new thread with the labelled transcript")
				}
				if strings.Contains(s, "recover-after-idle") && (missingAttaches != 1 || th.resumed || s != "User:\ncloud-reclaims-thread\n\nAssistant:\nsmoke-text\n\nUser:\nrecover-after-idle") {
					t.Error("did not recover a confirmed missing thread with exactly one full replay")
				}
				if s == "delta-must-not-replay" {
					t.Error("submitted an ungrounded delta after expiry")
				}
				if th.firstInput == "" {
					th.firstInput = s
				}
				select {
				case <-th.added:
					t.Error("duplicate user turn")
				default:
					close(th.added)
				}
				enc.Encode(obj{"turn": obj{"id": "turn", "status": "TURN_STATUS_IN_PROGRESS"}, "admissionOutcome": "ADD_USER_MESSAGE_RESPONSE_ADMISSION_OUTCOME_STARTED", "clientUserMessageId": q["clientUserMessageId"]})
			case service + "ThreadService/RespondServerRequest":
				want := obj{"dynamicToolCallResponse": obj{"success": !strings.HasSuffix(th.tool, "__shell"), "contentItems": obj{"values": []any{obj{"inputText": obj{"text": "synthetic-result"}}}}}}
				if th.tool == "" || q["requestId"] != "manager-1" || !reflect.DeepEqual(q["result"], want) {
					t.Error("tool result did not match original thread, request ID and output")
					w.WriteHeader(400)
					return
				}
				select {
				case <-th.answered:
					t.Error("duplicate tool result")
				default:
					close(th.answered)
				}
				enc.Encode(obj{})
			case service + "ThreadService/Attach":
				if th.resumed && th.firstInput == "cloud-reclaims-thread" {
					missingAttaches++
					w.WriteHeader(400)
					enc.Encode(obj{"code": 3, "message": "Client specified an invalid argument: unknown thread: " + tid})
					return
				}
				th.attaches++
				first := th.attaches == 1
				gate := th.added
				if !first && th.tool != "" {
					gate = th.answered
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.(http.Flusher).Flush()
				// Attach is live before admission; allow the unary RPC through concurrently.
				mu.Unlock()
				defer mu.Lock()
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
				notify := func(kind string, p obj) {
					p["threadId"] = tid
					enc.Encode(obj{"result": obj{"notification": obj{kind: obj{"params": p}}}})
				}
				notify("turnStarted", obj{"turn": obj{"id": "turn"}})
				if th.tool != "" && first {
					enc.Encode(obj{"result": obj{"serverRequest": obj{"itemToolCall": obj{"id": obj{"string": "manager-1"}, "params": obj{"threadId": tid, "turnId": "turn", "callId": "call-1", "tool": th.tool, "arguments": obj{}}}}}})
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				text := "smoke-text"
				if th.tool != "" && !first {
					text = "smoke-resumed-after-result"
				}
				notify("itemAgentMessageDelta", obj{"turnId": "turn", "itemId": "msg", "delta": text})
				notify("turnCompleted", obj{"turn": obj{"id": "turn", "status": "TURN_STATUS_COMPLETED"}})
			default:
				t.Errorf("unexpected Aeon method %s", rpc.Method)
				w.WriteHeader(400)
			}
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/grpc"
}
