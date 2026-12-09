package protocol

import (
	"errors"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"net/http"
	"strings"
	"testing"
)

func TestChatHistory(t *testing.T) {
	body := `{"model":"ignored","stream":true,"n":1,"messages":[
 {"role":"system","content":"sys"},{"role":"developer","content":"dev"},
 {"role":"user","content":"question"},{"role":"assistant","content":"checking","tool_calls":[{"type":"function","id":"x","function":{"name":"lookup","arguments":"{}"}}]},
 {"role":"tool","tool_call_id":"x","content":[{"type":"text","text":"answer"}]},
 {"role":"user","content":"continue"}],
 "tools":[{"type":"function","function":{"name":"lookup","description":"lookup desc","parameters":{"type":"object"}}}]}`
	r, e := Parse("openai", "native", []byte(body), http.Header{"X-Codex-Reasoning-Effort": {"high"}, "X-Codex-Service-Tier": {"priority"}})
	if e != nil {
		t.Fatal(e)
	}
	want := "User:\nquestion\n\nAssistant:\nchecking\n\nAssistant:\n[Function Call lookup (x)]: {}\n\nTool:\n[Result x]: answer\n\nUser:\ncontinue"
	if len(r.Input) != 1 || r.Input[0]["text"].(map[string]any)["text"] != want || len(r.Results) != 0 || r.Instructions != "sys" || r.DeveloperInstructions != "dev" || r.Model != "native" || r.Effort != "high" || r.ServiceTier != "fast" || len(r.Tools) != 1 || r.Tools[0].Name != "lookup" || r.Tools[0].Description != "lookup desc" || string(r.Tools[0].Schema) != `{"type":"object"}` {
		t.Fatalf("%+v", r)
	}
}

func TestFreshText(t *testing.T) {
	for _, tt := range []struct{ format, body string }{
		{"openai-response", `{"instructions":"sys","input":[{"role":"user","content":"first"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"second","annotations":[]}]},{"role":"user","content":"third"}]}`},
		{"claude", `{"system":[{"type":"text","text":"sys"}],"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"second"},{"role":"user","content":"third"}]}`},
	} {
		r, e := Parse(tt.format, "native", []byte(tt.body), nil)
		if e != nil {
			t.Fatal(e)
		}
		if r.Instructions != "sys" || r.Effort != "medium" || len(r.Input) != 1 || r.Input[0]["text"].(map[string]any)["text"] != "User:\nfirst\n\nAssistant:\nsecond\n\nUser:\nthird" {
			t.Fatalf("%s: %+v", tt.format, r)
		}
	}
}

func TestTrailingResults(t *testing.T) {
	for _, tt := range []struct {
		format, body, prev, effort string
		failed                     bool
	}{
		{"openai-response", `{"previous_response_id":"resp","reasoning":{"effort":"minimal"},"input":[{"type":"function_call_output","call_id":"b","output":"  latest\n"}]}`, "resp", "low", false},
		{"claude", `{"max_tokens":400,"thinking":{"type":"enabled","budget_tokens":20000},"messages":[{"role":"user","content":"ask"},{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"old"}]},{"role":"assistant","content":[{"type":"tool_use","id":"b","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","is_error":true,"content":[{"type":"text","text":"  latest\n"}]}]}]}`, "", "high", true},
	} {
		t.Run(tt.format, func(t *testing.T) {
			r, e := Parse(tt.format, "native", []byte(tt.body), nil)
			if e != nil {
				t.Fatal(e)
			}
			if r.PreviousID != tt.prev || r.Effort != tt.effort || len(r.Input) != 0 || len(r.Results) != 1 || r.Results[0].ID != "b" || r.Results[0].Text != "  latest\n" || r.Results[0].Failed != tt.failed {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestUnsupportedInputs(t *testing.T) {
	for _, tt := range []struct{ format, body string }{
		{"openai-response", `{"input":"SECRET","tools":[{"type":"web_search"}]}`},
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
		_, e := Parse(tt.format, "native", []byte(tt.body), nil)
		var pe *pluginabi.Error
		if !errors.As(e, &pe) || pe.Code != "request_scoped" || pe.HTTPStatus != 400 || strings.Contains(pe.Message, "SECRET") {
			t.Fatalf("invalid input not rejected safely: %s: %v", tt.body, e)
		}
	}
}
