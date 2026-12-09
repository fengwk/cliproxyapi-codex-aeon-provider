package protocol

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Report the one-based function ordinal and the protocol field, never arbitrary
// property names, tool arguments, descriptions, reference targets or values.
func marshalToolSchema(v any, field string, ordinal int) json.RawMessage {
	defer func() {
		if p := recover(); p != nil {
			issue, ok := p.(invalidInput)
			if !ok {
				panic(p)
			}
			if issue.detail == "" {
				issue.detail = "expected a supported inline schema with an object root"
			}
			panic(invalidInput{detail: fmt.Sprintf("Invalid %s schema for function tool #%d: %s.", field, ordinal, issue.detail)})
		}
	}()
	schema := obj(v)
	require(schema["type"] == "object")
	checkSchema(schema)
	raw, err := json.Marshal(schema)
	require(err == nil)
	return raw
}

// JSON Schema counts are mathematical integers (e.g. 2.0 and 2e3 qualify).
// Test the decimal places without rounding or expanding an untrusted exponent.
func schemaCount(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	s := n.String()
	var exp int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		// The decoder already validated the syntax. On overflow ParseInt returns
		// the signed limit, well beyond the number of places in a bounded request.
		exp, _ = strconv.ParseInt(s[i+1:], 10, 64)
		s = s[:i]
	}
	if strings.Trim(s, "-0.") == "" {
		return true // zero, including negative zero
	}
	if s[0] == '-' {
		return false
	}
	whole, fraction, _ := strings.Cut(s, ".")
	places := len(strings.TrimRight(fraction, "0"))
	if places == 0 {
		places = len(strings.TrimRight(whole, "0")) - len(whole)
	}
	return exp >= int64(places)
}

// A bounded, inline subset of JSON Schema. References (including external
// resources) and unsupported keywords fail closed rather than being stripped.
func checkSchema(x object) {
	for k, v := range x {
		switch k {
		case "type", "properties", "required", "items", "additionalProperties", "description", "title", "enum", "const", "anyOf", "oneOf", "allOf", "default":
			// Structure is checked below. Property names are not schema keywords.
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
			// decode uses json.Number; never round a bound through float64.
			if _, ok := v.(json.Number); !ok {
				panic(invalidInput{detail: k + " must be a JSON number"})
			}
		case "minItems", "maxItems", "minLength", "maxLength":
			if !schemaCount(v) {
				panic(invalidInput{detail: k + " must be a non-negative integer"})
			}
		case "$ref", "$recursiveRef", "$dynamicRef":
			panic(invalidInput{detail: "schema references are not supported"})
		default:
			panic(invalidInput{detail: "unsupported inline schema keyword"})
		}
	}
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
