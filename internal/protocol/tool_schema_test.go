package protocol

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestPiFunctionSchemaBounds(t *testing.T) {
	// Pi advertises these even on "hi": edit has minItems, LSP has minimum,
	// and create_goal has minLength and exclusiveMinimum. A Codex relay can
	// include a hosted image tool in the very same request.
	const schema = `{"type":"object","properties":{
		"edits":{"type":"array","minItems":1,"maxItems":4,"items":{"type":"string","minLength":1,"maxLength":2e3}},
		"line":{"type":"integer","minimum":1,"maximum":9007199254740993},
		"budget":{"anyOf":[{"type":"number","exclusiveMinimum":0,"exclusiveMaximum":5.125},{"type":"null"}]}
	}}`
	body := `{"input":"hi","tools":[{"type":"function","name":"fixture","parameters":` + schema + `},{"type":"image_generation","output_format":"png"}]}`
	r, err := ParseWire("openai-response", "m", []byte(body), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 1 || r.Tools[0].Name != "fixture" || !reflect.DeepEqual(decode(r.Tools[0].Schema), decode([]byte(schema))) {
		t.Fatal("the hosted image tool must be omitted and the complete function schema preserved without rounding")
	}
}

func TestBadFunctionSchemaDiagnostics(t *testing.T) {
	for _, tc := range []struct{ member, hint string }{
		{`"minItems":-1`, "minItems"},
		{`"maxLength":0.99999999999999999999`, "maxLength"},
		{`"minimum":"SECRET"`, "minimum"},
		{`"exclusiveMinimum":true`, "exclusiveMinimum"},
		{`"$ref":"https://example.invalid/SECRET"`, "reference"},
		{`"SECRET":1`, "keyword"},
	} {
		body := `{"input":"hi","tools":[{"type":"function","name":"a","parameters":{"type":"object"}},{"type":"function","name":"b","parameters":{"type":"object","properties":{"SECRET":{` + tc.member + `}}}}]}`
		_, err := ParseWire("openai-response", "m", []byte(body), nil)
		var wire *pluginabi.Error
		if !errors.As(err, &wire) || wire.HTTPStatus != 400 || wire.Code != "request_scoped" ||
			!strings.Contains(wire.Message, "function tool #2") || !strings.Contains(wire.Message, tc.hint) || strings.Contains(wire.Message, "SECRET") {
			t.Errorf("%s: expected a field-specific, sanitized tool schema error, got %v", tc.hint, err)
		}
	}
}
