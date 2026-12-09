//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

type obj = map[string]any

const native = "smoke-discovered"
const model = "codex-aeon/" + native
const service = "/oaiproto.codex_app_server_backend."

type thread struct {
	tool            bool
	attaches        int
	added, answered chan struct{}
}

func fakeAeon(t *testing.T) string {
	var mu sync.Mutex
	threads := map[string]*thread{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			Method  string
			Request obj
		}
		if r.Method != "POST" || r.URL.Path != "/grpc" || r.Header.Get("Authorization") != "Bearer test-synthetic" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rpc) != nil {
			t.Error("invalid Aeon RPC envelope, route or synthetic credential")
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("mock Aeon received %s", rpc.Method)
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
			threads[tid] = &thread{tool: len(values) > 0, added: make(chan struct{}), answered: make(chan struct{})}
			enc.Encode(obj{"thread": obj{"id": tid, "model": native}})
		default:
			if th == nil {
				t.Errorf("%s did not address an existing thread", rpc.Method)
				w.WriteHeader(404)
				return
			}
			switch rpc.Method {
			case service + "ThreadService/AddUserMessage":
				select {
				case <-th.added:
					t.Error("duplicate user turn")
				default:
					close(th.added)
				}
				enc.Encode(obj{"turn": obj{"id": "turn", "status": "TURN_STATUS_IN_PROGRESS"}, "admissionOutcome": "ADD_USER_MESSAGE_RESPONSE_ADMISSION_OUTCOME_STARTED", "clientUserMessageId": q["clientUserMessageId"]})
			case service + "ThreadService/RespondServerRequest":
				want := obj{"dynamicToolCallResponse": obj{"success": true, "contentItems": obj{"values": []any{obj{"inputText": obj{"text": "synthetic-result"}}}}}}
				if !th.tool || q["requestId"] != "manager-1" || !reflect.DeepEqual(q["result"], want) {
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
				th.attaches++
				first := th.attaches == 1
				gate := th.added
				if !first {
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
				if th.tool && first {
					enc.Encode(obj{"result": obj{"serverRequest": obj{"itemToolCall": obj{"id": obj{"string": "manager-1"}, "params": obj{"threadId": tid, "turnId": "turn", "callId": "call-1", "tool": "lookup", "arguments": obj{}}}}}})
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				text := "smoke-text"
				if th.tool && !first {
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
