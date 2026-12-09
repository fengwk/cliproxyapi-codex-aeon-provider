package protocol

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// Shapes from CPA v8.1.8's chat/claude -> codex converters. The host may
// further configure the canonical payload before invoking the executor.
func TestWireChatHistory(t *testing.T) {
	original := `{"messages":[{"role":"user","content":"original"},{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"x","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"x","content":"original result"},{"role":"user","content":"continue"}],"reasoning_effort":"low","n":1}`
	canonical := `{"model":"ignored","instructions":"","stream":true,"store":false,"parallel_tool_calls":true,"include":["reasoning.encrypted_content"],"reasoning":{"effort":"high"},"service_tier":"priority","tools":[{"type":"function","name":"lookup","description":"desc","parameters":{"type":"object"},"strict":false}],"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"question"}]},{"type":"function_call","call_id":"x","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"x","output":"answer"},{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}]}`
	r, e := ParseWire("codex", "native", []byte(canonical), []byte(original))
	if e != nil {
		t.Fatal(e)
	}
	want := "User:\nquestion\n\nAssistant:\n[Function Call lookup (x)]: {}\n\nTool:\n[Result x]: answer\n\nUser:\ncontinue"
	if len(r.Input) != 1 || r.Input[0]["text"].(object)["text"] != want || len(r.Results) != 0 || r.DeveloperInstructions != "sys" || r.Model != "native" || r.Effort != "high" || r.ServiceTier != "fast" || len(r.Tools) != 1 || r.Tools[0].Name != "lookup" || r.Tools[0].Description != "desc" || string(r.Tools[0].Schema) != `{"type":"object"}` {
		t.Fatalf("%+v", r)
	}
}
func TestWireClaudeResult(t *testing.T) {
	orig := `{"max_tokens":400,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"public summary","signature":""},{"type":"tool_use","id":"a","name":"lookup","input":{}},{"type":"tool_use","id":"b","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","is_error":true,"content":"old"},{"type":"tool_result","tool_use_id":"a","content":"old"}]}]}`
	canonical := `{"instructions":"","stream":true,"store":false,"include":["reasoning.encrypted_content"],"parallel_tool_calls":true,"max_output_tokens":400,"reasoning":{"effort":"high"},"input":[{"type":"function_call","name":"lookup","call_id":"a","arguments":"{}"},{"type":"function_call","name":"lookup","call_id":"b","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"first"},{"type":"function_call_output","call_id":"b","output":[{"type":"input_text","text":"second"}]}]}`
	r, e := ParseWire("codex", "native", []byte(canonical), []byte(orig))
	if e != nil || len(r.Results) != 2 || r.Results[0].Failed || !r.Results[1].Failed || r.Results[1].ID != "b" || r.Results[1].Text != "second" || r.Effort != "high" {
		t.Fatalf("%+v %v", r, e)
	}
	if _, e := ParseWire("claude", "m", []byte(canonical), []byte(strings.Replace(orig, `"tool_use_id":"b"`, `"tool_use_id":"z"`, 1))); e == nil {
		t.Fatal("unmatched source result")
	}
}
func TestNativeReplay(t *testing.T) {
	r, e := ParseWire("openai-response", "m", []byte(`{"previous_response_id":"resp","reasoning":{"effort":"minimal","summary":"auto"},"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"public"}]},{"type":"function_call_output","call_id":"b","output":"  latest\n"}]}`), nil)
	if e != nil || r.PreviousID != "resp" || r.Effort != "low" || len(r.Results) != 1 || r.Results[0].Text != "  latest\n" {
		t.Fatal(r, e)
	}
}
func TestClaudeTokenHintAndToolPresence(t *testing.T) {
	source := []byte(`{"max_tokens":40,"messages":[{"role":"user","content":"hello"}]}`)
	for _, test := range []struct {
		tools   string
		omitted bool
	}{{"", true}, {`,"tools":[]`, false}} {
		wire := []byte(`{"max_output_tokens":40,"input":"hello"` + test.tools + `}`)
		r, err := ParseWire("claude", "m", wire, source)
		if err != nil || (r.Tools == nil) != test.omitted {
			t.Fatal(r, err)
		}
		if _, err := ParseWire("openai", "m", wire, source); err == nil {
			t.Fatal("accepted Chat hard cap")
		}
	}
}

// A Codex relay may append a hosted image tool to an otherwise unchanged Responses request.
func TestOptionalHostedImageTool(t *testing.T) {
	const image = `{"type":"image_generation","output_format":"png"}`
	const f = `{"type":"function","name":"image_generation","description":"client function","parameters":{"type":"object"}}`
	const lookup = `{"type":"function","name":"lookup","parameters":{"type":"object"}}`
	for _, tc := range []struct{ name, plain, relayed string }{
		{"text only, no callable functions", `{"input":"hi","tools":[]}`, `{"input":"hi","tools":[` + image + `]}`},
		{"keep functions and their order", `{"input":"hi","tools":[` + f + `,` + lookup + `]}`, `{"input":"hi","tool_choice":"auto","tools":[` + f + `,` + image + `,` + lookup + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := ParseWire("openai-response", "m", []byte(tc.plain), nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseWire("openai-response", "m", []byte(tc.relayed), nil)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("relay changed parsed request: %+v, %v", got, err)
			}
		})
	}
	for _, choice := range []string{`{"type":"image_generation"}`, `"required"`} {
		_, err := ParseWire("openai-response", "m", []byte(`{"input":"hi","tools":[`+image+`],"tool_choice":`+choice+`}`), nil)
		var pe *pluginabi.Error
		if !errors.As(err, &pe) || pe.HTTPStatus != 400 || pe.Code != "request_scoped" || !strings.Contains(pe.Message, "image_generation") {
			t.Fatalf("forced image request: %v", err)
		}
	}
}

func TestUnsupportedInputs(t *testing.T) {
	for _, tt := range []struct{ format, body string }{
		{"openai", `{"n":2,"messages":[]}`}, {"claude", `{"messages":[],"output_config":{"format":{"type":"json_schema"}}}`}, {"openai-response", `{"input":[{"type":"reasoning","encrypted_content":"SECRET","summary":[]},{"role":"user","content":"hi"}]}`},
		{"openai-response", `{"input":"SECRET","tools":[{"type":"image_generation"},{"type":"web_search"}]}`},
		{"openai-response", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.invalid/SECRET"}]}],"tools":[{"type":"image_generation"}]}`},
		{"openai-response", `{"input":[{"role":"user","content":[{"type":"input_file","file_id":"SECRET"}]}]}`},
		{"openai-response", `{"input":"SECRET","text":{"format":{"type":"json_schema"}}}`},
		{"openai-response", `{"input":"SECRET","tools":[{"type":"function","name":"a b","parameters":{"type":"object"}}]}`},
		{"openai-response", `{"input":"SECRET","tools":[{"type":"function","name":"abc","parameters":{"type":"object","properties":{"x":{"$ref":"https://example.invalid"}}}}]}`},
		{"openai-response", `{"input":"SECRET","tools":[{"type":"function","name":"abc","parameters":{"type":"object","required":[1]}}]}`},
		{"openai-response", `{"input":"SECRET","service_tier":42}`},
		{"openai-response", `{"input":123,"input":"SECRET"}`},
		{"openai-response", `{"input":"SECRET"} {}`},
		{"openai-response", `{"input":[{"type":"function_call_output","call_id":"1","output":"SECRET"},{"role":"user","content":"continue"}]}`},
		{"openai", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/SECRET"}}]}]}`},
		{"openai", `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"x","function":{"name":"abc","arguments":"[]"}}]}]}`},
		{"claude", `{"messages":[{"role":"user","content":"SECRET"}],"tool_choice":{"type":"any"}}`},
		{"claude", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":[{"type":"image","source":{}}]}]}]}`},
	} {
		canonical := []byte(tt.body)
		var original []byte
		if tt.format != "openai-response" {
			original = canonical
			canonical = []byte(`{"input":"host text"}`)
		}
		_, e := ParseWire(tt.format, "native", canonical, original)
		var pe *pluginabi.Error
		if !errors.As(e, &pe) || pe.Code != "request_scoped" || pe.HTTPStatus != 400 || strings.Contains(pe.Message, "SECRET") {
			t.Fatalf("invalid input not rejected safely: %s: %v", tt.body, e)
		}
	}
}
