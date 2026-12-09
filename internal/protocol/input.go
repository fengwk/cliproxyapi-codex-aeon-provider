// Package protocol adapts client wire formats to the native Aeon request.
package protocol

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
)

type object = map[string]any

// invalidInput unwinds nested validators. Only this private value is caught at
// the API boundary; no client data or decoder errors enter the ABI error.
type invalidInput struct{}

func require(ok bool) {
	if !ok {
		panic(invalidInput{})
	}
}
func obj(v any) object { o, ok := v.(object); require(ok); return o }
func arr(v any) []any  { a, ok := v.([]any); require(ok); return a }
func str(v any) string { s, ok := v.(string); require(ok); return s }
func flag(v any) bool  { b, ok := v.(bool); require(ok); return b }
func integer(v any) int64 {
	n, ok := v.(json.Number)
	require(ok)
	i, e := n.Int64()
	require(e == nil)
	return i
}
func opt(o object, k string) string {
	if v, ok := o[k]; ok {
		return str(v)
	}
	return ""
}
func allowedFields(o object, allowed string) {
	for k := range o {
		require(one(k, allowed))
	}
}
func one(s, choices string) bool {
	return s != "" && !strings.Contains(s, " ") && strings.Contains(" "+choices+" ", " "+s+" ")
}
func decode(data []byte) any {
	require(len(data) <= 4<<20 && utf8.Valid(data))
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	remaining := 100000
	var value func(int) any
	value = func(depth int) any {
		remaining--
		require(depth <= 64 && remaining >= 0)
		t, e := d.Token()
		require(e == nil)
		switch t {
		case json.Delim('{'):
			o := object{}
			for d.More() {
				key, e := d.Token()
				require(e == nil)
				k := str(key)
				_, dup := o[k]
				require(!dup)
				o[k] = value(depth + 1)
			}
			_, e = d.Token()
			require(e == nil)
			return o
		case json.Delim('['):
			a := []any{}
			for d.More() {
				a = append(a, value(depth+1))
			}
			_, e = d.Token()
			require(e == nil)
			return a
		default:
			return t
		}
	}
	v := value(0)
	_, e := d.Token()
	require(e == io.EOF)
	return v
}

// Parse uses the host-selected model, never the untrusted body model.
func Parse(format, nativeModel string, body []byte, headers http.Header) (request aeon.Request, err error) {
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(invalidInput); !ok {
				panic(p)
			}
			request = aeon.Request{}
			err = aeon.Fail(400, "request_scoped", "Invalid or unsupported request content or option.")
		}
	}()
	require(strings.TrimSpace(nativeModel) != "")
	o := obj(decode(body))
	common := "model tools tool_choice stream metadata service_tier "
	var extra string
	switch format {
	case "openai-response":
		extra = "input instructions previous_response_id reasoning text store parallel_tool_calls"
	case "openai":
		extra = "messages reasoning_effort response_format n stream_options store parallel_tool_calls"
	case "claude":
		extra = "messages system thinking output_config max_tokens"
	default:
		require(false)
	}
	allowedFields(o, common+extra)
	r := aeon.Request{Model: nativeModel, Effort: "medium"}
	_ = opt(o, "model")
	for _, k := range []string{"stream", "store", "parallel_tool_calls"} {
		if v, ok := o[k]; ok {
			b := flag(v)
			require(k == "stream" || k == "store" && !b || k == "parallel_tool_calls" && b)
		}
	}
	if v, ok := o["metadata"]; ok {
		for _, x := range obj(v) {
			_ = str(x)
		}
	}
	if v, ok := o["n"]; ok {
		require(integer(v) == 1)
	}
	if v, ok := o["max_tokens"]; ok {
		require(integer(v) > 0)
	} // Claude requires this hint; native API has no output cap.
	if v, ok := o["stream_options"]; ok {
		x := obj(v)
		allowedFields(x, "include_usage")
		if y, ok := x["include_usage"]; ok {
			flag(y)
		}
	}
	if v, ok := o["tool_choice"]; ok {
		if format == "claude" {
			x := obj(v)
			allowedFields(x, "type")
			v = x["type"]
		}
		require(v == "auto")
	}
	if v, ok := o["text"]; ok {
		x := obj(v)
		allowedFields(x, "format")
		if y, ok := x["format"]; ok {
			plainFormat(y)
		}
	}
	if v, ok := o["response_format"]; ok {
		plainFormat(v)
	}
	if _, present := o["service_tier"]; !present && headers.Get("X-Codex-Service-Tier") != "" {
		o["service_tier"] = headers.Get("X-Codex-Service-Tier")
	}
	if v := o["service_tier"]; v != nil {
		s := str(v)
		switch s {
		case "auto", "standard", "standard_only", "default":
		case "fast", "priority":
			r.ServiceTier = "fast"
		case "ultrafast", "flex":
			r.ServiceTier = s
		default:
			require(false)
		}
	}
	if v, ok := o["thinking"]; ok {
		x := obj(v)
		switch x["type"] {
		case "disabled", "adaptive":
			allowedFields(x, "type")
			if x["type"] == "disabled" {
				r.Effort = "low"
			} else {
				r.Effort = "high"
			}
		case "enabled":
			allowedFields(x, "type budget_tokens")
			n := integer(x["budget_tokens"])
			require(n > 0)
			switch {
			case n <= 4096:
				r.Effort = "low"
			case n <= 12000:
				r.Effort = "medium"
			case n <= 24000:
				r.Effort = "high"
			case n <= 48000:
				r.Effort = "xhigh"
			default:
				r.Effort = "max"
			}
		default:
			require(false)
		}
	}
	effort := opt(o, "reasoning_effort")
	for _, k := range []string{"reasoning", "output_config"} {
		if v, ok := o[k]; ok {
			x := obj(v)
			allowedFields(x, "effort")
			effort = opt(x, "effort")
		}
	}
	if effort == "" && o["thinking"] == nil {
		effort = headers.Get("X-Codex-Reasoning-Effort")
	}
	switch effort {
	case "":
	case "none", "minimal":
		r.Effort = "low"
	case "low", "medium", "high", "xhigh", "max":
		r.Effort = effort
	default:
		require(false)
	}
	if v, ok := o["tools"]; ok {
		r.Tools = parseTools(format, arr(v))
	}
	h := history{}
	if format == "openai-response" {
		if v := o["previous_response_id"]; v != nil {
			r.PreviousID = identifier(v)
		}
		r.Instructions = opt(o, "instructions")
		if s, ok := o["input"].(string); ok {
			h.say("User", s)
		} else {
			for _, v := range arr(o["input"]) {
				h.response(v)
			}
		}
	} else {
		if v, ok := o["system"]; ok {
			r.Instructions = content(v, "text")
		}
		for _, v := range arr(o["messages"]) {
			if format == "claude" {
				h.claude(obj(v))
			} else {
				h.chat(obj(v))
			}
		}
	}
	h.finish(&r)
	return r, nil
}
func plainFormat(v any) { x := obj(v); allowedFields(x, "type"); require(x["type"] == "text") }

var namePattern = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

func name(v any) string {
	s := str(v)
	require(namePattern.MatchString(s))
	require(!one(s, "exec_command write_stdin apply_patch view_image list_mcp_resources list_mcp_resource_templates read_mcp_resource wait_for_environment clock__curr_time image_gen__imagegen message_user__request_user_input exec wait request_user_input_async send_message_to_user_async spawn_agent send_message wait_agent list_agents interrupt_agent followup_task shell shell_command local_shell update_plan request_user_input send_input close_agent resume_agent"))
	return s
}
func parseTools(format string, a []any) []aeon.Tool {
	require(len(a) <= 256)
	seen := map[string]bool{}
	var out []aeon.Tool
	for _, v := range a {
		x := obj(v)
		key := "parameters"
		switch format {
		case "claude":
			allowedFields(x, "name description input_schema type")
			require(x["type"] == nil || x["type"] == "custom")
			key = "input_schema"
		case "openai":
			allowedFields(x, "type function")
			require(x["type"] == "function")
			x = obj(x["function"])
			allowedFields(x, "name description parameters strict")
		default:
			allowedFields(x, "type name description parameters strict")
			require(x["type"] == "function")
		}
		if y, ok := x["strict"]; ok {
			require(!flag(y))
		}
		n := name(x["name"])
		require(!seen[n])
		seen[n] = true
		schema := obj(x[key])
		require(schema["type"] == "object")
		checkSchema(schema)
		raw, e := json.Marshal(schema)
		require(e == nil)
		out = append(out, aeon.Tool{Name: n, Description: opt(x, "description"), Schema: raw})
	}
	return out
}

// A bounded, inline subset of JSON Schema. References (including external
// resources) and unsupported keywords fail closed rather than being stripped.
func checkSchema(x object) {
	allowedFields(x, "type properties required items additionalProperties description title enum const anyOf oneOf allOf default")
	if v, ok := x["type"]; ok {
		types := []any{v}
		if a, ok := v.([]any); ok {
			types = a
		}
		require(len(types) > 0)
		for _, t := range types {
			require(one(str(t), "object array string number integer boolean null"))
		}
	}
	for _, k := range []string{"description", "title"} {
		_ = opt(x, k)
	}
	if v, ok := x["properties"]; ok {
		for _, p := range obj(v) {
			checkSchema(obj(p))
		}
	}
	if v, ok := x["required"]; ok {
		for _, p := range arr(v) {
			_ = str(p)
		}
	}
	for _, k := range []string{"items", "additionalProperties"} {
		if v, ok := x[k]; ok {
			if _, ok := v.(bool); !ok {
				checkSchema(obj(v))
			}
		}
	}
	if v, ok := x["enum"]; ok {
		require(len(arr(v)) > 0)
	}
	for _, k := range []string{"anyOf", "oneOf", "allOf"} {
		if v, ok := x[k]; ok {
			a := arr(v)
			require(len(a) > 0)
			for _, p := range a {
				checkSchema(obj(p))
			}
		}
	}
}
