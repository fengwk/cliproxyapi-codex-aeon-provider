package protocol_test

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/protocol"
)

// Capture what crosses the cloud boundary; a local parsed role array alone does not
// prove that an upstream thread was resumed or that only a delta was transmitted.
type historyCloud struct{ steps, inputs []string }

func (c *historyCloud) Unary(_ context.Context, method string, req, result any) error {
	op := strings.TrimPrefix(method, aeon.Thread)
	c.steps = append(c.steps, op)
	switch op {
	case "Prewarm":
		return json.Unmarshal([]byte(`{"thread":{"id":"cloud-thread"}}`), result)
	case "Resume":
		return nil
	case "AddUserMessage":
		v := req.(map[string]any)["input"].(map[string]any)["values"].([]map[string]any)
		c.inputs = append(c.inputs, v[0]["text"].(map[string]any)["text"].(string))
		return json.Unmarshal([]byte(`{"turn":{"id":"turn"}}`), result)
	}
	panic("unexpected fixture RPC")
}
func (c *historyCloud) Attach(_ context.Context, id string) (io.ReadCloser, error) {
	c.steps = append(c.steps, "Attach:"+id)
	return io.NopCloser(strings.NewReader(`{"result":{"notification":{"itemAgentMessageDelta":{"params":{"threadId":"cloud-thread","turnId":"turn","delta":"answer"}}}}}
{"result":{"notification":{"turnCompleted":{"params":{"threadId":"cloud-thread","turn":{"id":"turn","status":"TURN_STATUS_COMPLETED"}}}}}}`)), nil
}
func TestPIStyleFullHistoryAndRestart(t *testing.T) {
	scope := aeon.Scope{AuthID: "bound-account-and-caller", SessionID: "one-pi-session"}
	const transcript = `{"input":[{"role":"user","content":"first"},{"role":"assistant","content":"answer"},{"role":"user","content":"next"}]}`
	cloud := new(historyCloud)
	run := func(engine *aeon.Engine, body, id string, strict bool) error {
		req, err := protocol.ParseWire("openai-response", "model", []byte(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.RejectTranscript = strict
		return engine.Run(t.Context(), cloud, scope, req, id, func(aeon.Event) error { return nil })
	}
	e := aeon.NewEngine()
	if err := run(e, `{"input":"first","tools":[{"type":"image_generation","output_format":"png"}],"store":false,"prompt_cache_key":"pi-session","reasoning":{"effort":"medium","summary":"auto"},"include":["reasoning.encrypted_content"]}`, "one", true); err != nil {
		t.Fatal(err)
	}
	cloud.steps = nil
	if err := run(e, transcript, "two", true); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cloud.steps, []string{"Resume", "Attach:cloud-thread", "AddUserMessage"}) ||
		!reflect.DeepEqual(cloud.inputs, []string{"first", "next"}) {
		t.Fatalf("warm continuation: %v, %q", cloud.steps, cloud.inputs)
	}
	cloud.steps = nil
	fresh := aeon.NewEngine() // identical client/credential and the same still-available cloud, but no local state
	if err := run(fresh, `{"previous_response_id":"two","input":"again"}`, "three", false); err == nil || aeon.WireError(err).HTTPStatus != 400 {
		t.Fatalf("expected a stale handle rejection, got %v", err)
	}
	if err := run(fresh, transcript, "four", true); err == nil || aeon.WireError(err).HTTPStatus != 409 {
		t.Fatalf("expected strict refusal, got %v", err)
	}
	if len(cloud.steps) != 0 {
		t.Fatalf("unexpected RPC on rejected recovery: %v", cloud.steps)
	}
	if err := run(fresh, transcript, "five", false); err != nil {
		t.Fatal(err)
	}
	if cloud.steps[0] != "Prewarm" || cloud.inputs[len(cloud.inputs)-1] != "User:\nfirst\n\nAssistant:\nanswer\n\nUser:\nnext" {
		t.Fatalf("cold replay: %v, %q", cloud.steps, cloud.inputs)
	}
}
