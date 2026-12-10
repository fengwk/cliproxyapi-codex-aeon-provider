package aeon

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const (
	finish = `{"result":{"notification":{"turnCompleted":{"params":{"threadId":"t","turn":{"id":"u","status":"TURN_STATUS_COMPLETED"}}}}}}`
	call1  = `{"result":{"serverRequest":{"itemToolCall":{"id":{"integer":12},"params":{"threadId":"t","turnId":"u","tool":"@registered","arguments":{"n":1}}}}}}`
	call2  = `{"result":{"serverRequest":{"itemToolCall":{"id":{"string":"two"},"params":{"threadId":"t","turnId":"u","tool":"@registered","arguments":"{}"}}}}}`
)

type engineRPC struct {
	t         *testing.T
	lines     string
	steps     []string
	responses []object
	wireName  string
	hold      bool
	forbid    string // stage refused with 403 for full-access threads; "always" refuses every Prewarm
	policies  []bool // whether each Prewarm requested the full-access overrides
}

func (f *engineRPC) forbids(stage string) bool {
	if f.forbid == "always" {
		return stage == "Prewarm"
	}
	return f.forbid == stage && len(f.policies) > 0 && f.policies[len(f.policies)-1]
}

type closingReader struct {
	io.Reader
	io.Closer
}

func (f *engineRPC) Attach(ctx context.Context, thread string) (io.ReadCloser, error) {
	if thread != "t" {
		f.t.Fatal(thread)
	}
	f.steps = append(f.steps, "Attach")
	if f.forbids("Attach") {
		return nil, rpcFailure(403, "")
	}
	rd := iotest.OneByteReader(strings.NewReader(strings.ReplaceAll(f.lines, "@registered", f.wireName) + "\n"))
	if f.hold {
		r, w := io.Pipe()
		f.t.Cleanup(func() { w.Close() })
		return closingReader{io.MultiReader(rd, r), r}, nil
	}
	return io.NopCloser(rd), nil
}
func (f *engineRPC) Unary(ctx context.Context, method string, request, result any) error {
	op := strings.TrimPrefix(method, Thread)
	f.steps = append(f.steps, op)
	p := request.(object)
	switch op {
	case "Prewarm":
		if tools, ok := p["dynamicTools"].(object); ok {
			fn := tools["values"].([]object)[0]["function"].(object)
			f.wireName = fn["name"].(string)
		}
		full := p["sandbox"] == "SANDBOX_MODE_DANGER_FULL_ACCESS" && reflect.DeepEqual(p["approvalPolicy"], object{"string": "ASK_FOR_APPROVAL_STRING_NEVER"})
		if !full && (p["sandbox"] != nil || p["approvalPolicy"] != nil) || p["threadSource"] != "aeon_child" || p["ephemeral"] != true || !reflect.DeepEqual(p["config"], object{"features": object{"flags": object{"apps": false}}, "model_context_window": 872000}) {
			f.t.Fatal(p)
		}
		f.policies = append(f.policies, full)
		if f.forbids(op) {
			return rpcFailure(403, "")
		}
		return json.Unmarshal([]byte(`{"thread":{"id":"t"}}`), result)
	case "Resume":
		return nil
	case "AddUserMessage":
		if f.forbids(op) {
			return rpcFailure(403, "")
		}
		return json.Unmarshal([]byte(`{"turn":{"id":"u"}}`), result)
	case "RespondServerRequest":
		f.responses = append(f.responses, p)
		return nil
	default:
		f.t.Fatalf("unexpected %s", op)
		return nil
	}
}

const testAuthIndex = "0123456789abcdef"

func testScope(auth, session string) Scope {
	return Scope{AuthID: auth, SessionID: session, SourceAuthIndex: testAuthIndex}
}

func baseRequest() Request {
	return Request{Model: "model", Input: []object{{"text": "hi"}}, Tools: []Tool{{Name: "read", Schema: json.RawMessage(`{"type":"object"}`)}}}
}
func TestEngineContinuation(t *testing.T) {
	e := NewEngine()
	rpc := &engineRPC{t: t, lines: call1 + "\n" + call2, hold: true}
	scope := testScope("a", "s")
	ctx := t.Context()
	r := baseRequest()
	var calls []Call
	emit := func(ev Event) error {
		rpc.steps = append(rpc.steps, ev.Kind)
		if ev.Kind == "tool" {
			calls = append(calls, ev.Call)
		}
		return nil
	}
	if err := e.Run(ctx, rpc, scope, r, "r1", emit); err != nil {
		t.Fatal(err)
	}
	if strings.Join(rpc.steps, ",") != "Prewarm,Attach,AddUserMessage,start,tool,tool,done" || len(calls) != 2 || calls[0].Name != "read" || calls[1].Name != "read" || calls[0].Arguments != `{"n":1}` {
		t.Fatal(rpc.steps, calls)
	}
	r.Results = []ToolResult{{calls[1].ID, "second", true}, {calls[0].ID, "first", false}}
	rpc.steps = nil
	for _, s := range []Scope{testScope("b", "s"), testScope("a", "other")} {
		if err := e.Run(ctx, rpc, s, r, "denied", emit); err == nil {
			t.Fatal("foreign continuation")
		}
	}
	r.Model = "other"
	if err := e.Run(ctx, rpc, scope, r, "denied", emit); err == nil {
		t.Fatal("foreign model")
	}
	r.Model = "model"
	rpc.hold = false
	rpc.lines = call1 + "\n" + call2 + "\n" + finish
	if err := e.Run(ctx, rpc, scope, r, "r2", emit); err != nil {
		t.Fatal(err)
	}
	if strings.Join(rpc.steps, ",") != "Attach,RespondServerRequest,RespondServerRequest,start,done" {
		t.Fatal(rpc.steps)
	}
	for i, id := range []string{"two", "12"} {
		want := object{"threadId": "t", "requestId": id, "result": object{"dynamicToolCallResponse": object{"success": !r.Results[i].Failed, "contentItems": object{"values": []object{{"inputText": object{"text": r.Results[i].Text}}}}}}}
		if !reflect.DeepEqual(rpc.responses[i], want) {
			t.Fatal(rpc.responses[i])
		}
	}
	if err := e.Run(ctx, rpc, scope, r, "replay", emit); err == nil {
		t.Fatal("answered call reused")
	}
	r.Results = nil
	r.PreviousID = "r1"
	if err := e.Run(ctx, rpc, scope, r, "stale", emit); err == nil {
		t.Fatal("stale parent reused")
	}
	r.PreviousID = "r2"
	rpc.steps = nil
	rpc.lines = finish
	if err := e.Run(ctx, rpc, scope, r, "r3", emit); err != nil || strings.Join(rpc.steps, ",") != "Resume,Attach,AddUserMessage,start,done" {
		t.Fatal(err, rpc.steps)
	}
}

// Magpie's thread policy: request full access, and if the workspace forbids it
// before the message is admitted, use one thread with the workspace defaults.
func TestFullAccessThreadFallsBackOnce(t *testing.T) {
	for _, tc := range []struct {
		forbid, steps string
		policies      []bool
		status        int
	}{
		{"", "Prewarm,Attach,AddUserMessage,start,done", []bool{true}, 0},
		{"Prewarm", "Prewarm,Prewarm,Attach,AddUserMessage,start,done", []bool{true, false}, 0},
		{"Attach", "Prewarm,Attach,Prewarm,Attach,AddUserMessage,start,done", []bool{true, false}, 0},
		{"AddUserMessage", "Prewarm,Attach,AddUserMessage,Prewarm,Attach,AddUserMessage,start,done", []bool{true, false}, 0},
		{"always", "Prewarm,Prewarm", []bool{true, false}, 403},
	} {
		t.Run("forbid="+tc.forbid, func(t *testing.T) {
			f := &engineRPC{t: t, lines: finish, forbid: tc.forbid}
			err := NewEngine().Run(t.Context(), f, testScope("a", "s"), baseRequest(), "r", func(ev Event) error {
				f.steps = append(f.steps, ev.Kind)
				return nil
			})
			if (err == nil) != (tc.status == 0) || err != nil && WireError(err).HTTPStatus != tc.status ||
				strings.Join(f.steps, ",") != tc.steps || !reflect.DeepEqual(f.policies, tc.policies) {
				t.Fatal(err, f.steps, f.policies)
			}
		})
	}
}

// A continued thread holds cloud history, so a refusal is returned, not hidden
// behind a replacement thread.
func TestContinuationKeepsItsThreadWhenForbidden(t *testing.T) {
	e, scope := NewEngine(), testScope("a", "s")
	f := &engineRPC{t: t, lines: finish}
	if err := e.Run(t.Context(), f, scope, baseRequest(), "r1", func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	r := baseRequest()
	r.PreviousID = "r1"
	f.steps, f.forbid = nil, "AddUserMessage"
	err := e.Run(t.Context(), f, scope, r, "r2", func(Event) error { return nil })
	if err == nil || WireError(err).HTTPStatus != 403 || strings.Join(f.steps, ",") != "Resume,Attach,AddUserMessage" {
		t.Fatal(err, f.steps)
	}
}

func TestCloudServerRequestIsDeclinedOnce(t *testing.T) {
	approval := `{"result":{"serverRequest":{"itemCommandExecutionRequestApproval":{"id":{"integer":7},"params":{"threadId":"t","turnId":"u"}}}}}`
	f := &engineRPC{t: t, lines: approval + "\n" + approval + "\n" + finish}
	err := NewEngine().Run(t.Context(), f, testScope("a", "s"), baseRequest(), "r", func(ev Event) error {
		f.steps = append(f.steps, ev.Kind)
		return nil
	})
	want := object{"threadId": "t", "requestId": "7", "error": object{"code": -32601, "message": "Use the provided client dynamic tools instead of built-in cloud sandbox tools."}}
	if err != nil || len(f.responses) != 1 || !reflect.DeepEqual(f.responses[0], want) || strings.Join(f.steps, ",") != "Prewarm,Attach,AddUserMessage,start,RespondServerRequest,done" {
		t.Fatal(err, f.steps, f.responses)
	}
}

func TestPendingResultWithoutToolsDoesNotAuthorizeAnotherCall(t *testing.T) {
	e, scope := NewEngine(), testScope("a", "s")
	rpc := &engineRPC{t: t, lines: call1}
	r := baseRequest()
	var calls []Call
	collect := func(ev Event) error {
		if ev.Kind == "tool" {
			calls = append(calls, ev.Call)
		}
		return nil
	}
	if err := e.Run(t.Context(), rpc, scope, r, "r1", collect); err != nil || len(calls) != 1 {
		t.Fatalf("expected a pending client call: %v", err)
	}
	r = Request{Model: r.Model, PreviousID: "r1", Tools: []Tool{}, Results: []ToolResult{{ID: calls[0].ID, Text: "ok"}}}
	rpc.lines = call1 + "\n" + call2
	err := e.Run(t.Context(), rpc, scope, r, "r2", collect)
	if err == nil || WireError(err).HTTPStatus != 409 || len(rpc.responses) != 1 || len(calls) != 1 {
		t.Fatalf("expected to return the old result but refuse the new call: %v", err)
	}
}

func TestEngineInvalidTerminal(t *testing.T) {
	for name, lines := range map[string]string{"truncated": `{"result":`, "missing completion": `{}`, "late error": finish + "\n" + `{"error":{"code":"INTERNAL"}}`, "failed": strings.Replace(finish, "STATUS_COMPLETED", "STATUS_FAILED", 1), "undeclared prefixed tool": strings.Replace(call1, "@registered", toolPrefix(testAuthIndex)+"write", 1), "bare client name": strings.Replace(call1, "@registered", "read", 1), "foreign namespace": strings.Replace(call1, `"tool":"@registered"`, `"namespace":"cloud","tool":"@registered"`, 1)} {
		t.Run(name, func(t *testing.T) {
			e := NewEngine()
			f := &engineRPC{t: t, lines: lines}
			err := e.Run(t.Context(), f, testScope("a", "s"), baseRequest(), "r", func(ev Event) error {
				if ev.Kind != "start" {
					t.Fatalf("unexpected event %s", ev.Kind)
				}
				return nil
			})
			if err == nil || len(e.chains) != 0 {
				t.Fatal("accepted bad stream")
			}
		})
	}
}

func TestTextCompletionWithoutDuplicateDeltas(t *testing.T) {
	f := &engineRPC{t: t, lines: strings.Join([]string{
		`{"result":{"notification":{"itemCompleted":{"params":{"threadId":"t","turnId":"u","item":{"agentMessage":{"id":"a","text":"complete only"}}}}}}}`,
		`{"result":{"notification":{"itemAgentMessageDelta":{"params":{"threadId":"t","turnId":"u","itemId":"b","delta":" part"}}}}}`,
		`{"result":{"notification":{"itemCompleted":{"params":{"threadId":"t","turnId":"u","item":{"agentMessage":{"id":"b","text":" partial"}}}}}}}`, finish}, "\n")}
	var got strings.Builder
	err := NewEngine().Run(t.Context(), f, testScope("auth", "session"), baseRequest(), "response", func(e Event) error {
		if e.Kind == "text" {
			got.WriteString(e.Text)
		}
		return nil
	})
	if err != nil || got.String() != "complete only partial" {
		t.Fatalf("unexpected completed text: %q, %v", got.String(), err)
	}
}

func TestMissingThreadRequiresSpecificLookupDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		gone   bool
	}{
		{400, `{"message":"Client specified an invalid argument: unknown thread: synthetic"}`, true},
		{404, `{"error":{"message":"thread not found"}}`, true},
		{400, `{"message":"invalid model","request_debug":"unknown thread"}`, false},
		{403, `{"message":"unknown thread"}`, false},
		{404, "route not found", false},
	} {
		if got := missingThread(tc.status, []byte(tc.body)); got != tc.gone {
			t.Errorf("unexpected missing-thread classification for status %d", tc.status)
		}
	}
}

func TestUncertainSubmissionIsNotReplayable(t *testing.T) {
	for _, tc := range []struct {
		status  int
		partial bool
		code    string
	}{
		{429, false, "upstream_error"}, {502, false, "stream_truncated"}, {429, true, "stream_truncated"},
	} {
		e := WireError(submissionError(rpcFailure(tc.status, "7"), tc.partial))
		if e.Code != tc.code || e.HTTPStatus != tc.status || e.RetryAfterSeconds != 7 {
			t.Fatal(e)
		}
	}
}

func TestEngineBounds(t *testing.T) {
	e := NewEngine()
	r := baseRequest()
	key := chainKey{testScope("a", "s"), r.Model, "expired"}
	e.chains[key] = &chain{expires: time.Now().Add(-time.Hour)}
	r.PreviousID = key.id
	key.id = "fresh"
	if _, err := e.acquire(key, r); err == nil || len(e.chains) != 0 {
		t.Fatal("expired parent accepted")
	}
	r.PreviousID = ""
	for i := range maxChains {
		key.id = strconv.Itoa(i)
		if _, err := e.acquire(key, r); err != nil {
			t.Fatal(err)
		}
	}
	key.id = "overflow"
	if _, err := e.acquire(key, r); err == nil {
		t.Fatal("evicted active turn")
	}
	key.id = "0"
	e.chains[key].expires = time.Now().Add(time.Minute)
	key.id = "overflow"
	if _, err := e.acquire(key, r); err != nil || len(e.chains) != maxChains {
		t.Fatal("idle slot was not reclaimed", err)
	}
	key.id = "0"
	if e.chains[key] != nil {
		t.Fatal("stale slot retained")
	}
}

func TestEngineCancelActiveContinuation(t *testing.T) {
	e := NewEngine()
	scope := testScope("a", "s")
	r := baseRequest()
	f := &engineRPC{t: t, lines: finish}
	if err := e.Run(t.Context(), f, scope, r, "parent", func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	r.PreviousID = "parent"
	f.hold = true
	f.lines = ""
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.Run(ctx, f, scope, r, "current", func(ev Event) error {
			if ev.Kind == "start" {
				close(start)
			}
			return nil
		})
	}()
	<-start
	for _, id := range []string{"parent", "current"} {
		other := r
		other.PreviousID = id
		if err := e.Run(ctx, nil, scope, other, "other", nil); err == nil {
			t.Fatal("concurrent continuation")
		}
	}
	cancel()
	if err := <-done; err != context.Canceled || len(e.chains) != 0 {
		t.Fatal("canceled turn retained", err)
	}
}

func TestEnginePublicEvents(t *testing.T) {
	notif := func(kind, thread, turn string) string {
		return `{"result":{"notification":{"` + kind + `":{"params":{"threadId":"` + thread + `","turnId":"` + turn + `","delta":"ok"}}}}}`
	}
	lines := []string{notif("itemAgentMessageDelta", "other", "u"), notif("itemAgentMessageDelta", "t", "old"), notif("itemReasoningTextDelta", "t", "u"), notif("itemReasoningSummaryTextDelta", "t", "u"), notif("itemAgentMessageDelta", "t", "u"), `{"result":{"notification":{"threadTokenUsageUpdated":{"params":{"threadId":"t","tokenUsage":{"last":{"inputTokens":"42","outputTokens":3}}}}}}}`, finish}
	var events []Event
	err := NewEngine().Run(t.Context(), &engineRPC{t: t, lines: strings.Join(lines, "\n")}, testScope("a", "s"), baseRequest(), "r", func(ev Event) error { events = append(events, ev); return nil })
	want := []Event{{Kind: "start"}, {Kind: "summary", Text: "ok"}, {Kind: "text", Text: "ok"}, {Kind: "usage", Usage: Usage{Input: 42, Output: 3}}, {Kind: "done"}}
	if err != nil || !reflect.DeepEqual(events, want) {
		t.Fatal(events, err)
	}
}
