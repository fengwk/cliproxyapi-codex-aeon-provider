// Package accounts handles RPCs scoped to the host-selected auth document.
package accounts

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const provider = aeon.ProviderID
const maxDocument = 1 << 20

func invalid() error   { return aeon.Fail(401, "auth_failure", "invalid or disabled Aeon auth document") }
func malformed() error { return aeon.Fail(400, "invalid_request", "malformed account request") }
func safe(s string) bool {
	if len(s) == 0 || len(s) > 32768 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func doc(b []byte) (map[string]any, error) {
	var m map[string]any
	if len(b) > maxDocument || !json.Valid(b) {
		return nil, invalid()
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&m) != nil || m == nil {
		return nil, invalid()
	}
	return m, nil
}
func validate(m map[string]any) error {
	if _, alias := m[refKey]; alias {
		return validateAlias(m)
	}
	if m["type"] != provider || !safe(str(m, "access_token")) {
		return invalid()
	}
	for _, k := range []string{"refresh_token", "account_id"} {
		if _, ok := m[k]; ok && !safe(str(m, k)) {
			return invalid()
		}
	}
	if _, ok := m["disabled"]; ok {
		if _, ok := m["disabled"].(bool); !ok {
			return invalid()
		}
	}
	return nil
}

// selected never reads files or takes a token from attributes. A storage record,
// if present, must itself be owned; metadata cannot relabel another auth type.
func selected(meta map[string]any, attr map[string]string, b []byte) (map[string]any, error) {
	if typ, ok := meta["type"]; ok && typ != provider {
		return nil, invalid()
	}
	if disabled, ok := meta["disabled"]; ok && disabled != false {
		return nil, invalid()
	}
	if s := attr["disabled"]; s != "" && s != "false" {
		return nil, invalid()
	}
	m := meta
	if len(b) > 0 {
		var err error
		m, err = doc(b)
		if err != nil {
			return nil, err
		}
	}
	if idx, ok := meta[refKey]; ok && (str(m, refKey) == "" || idx != str(m, refKey)) {
		return nil, invalid()
	}
	if _, ok := m[refKey]; ok {
		for _, k := range []string{"access_token", "refresh_token", "account_id", "expired", "expires_at", "api_key", "id_token"} {
			if _, mixed := attr[k]; mixed {
				return nil, invalid()
			}
		}
		if v, ok := attr[refKey]; ok && v != str(m, refKey) {
			return nil, invalid()
		}
		for k := range meta {
			if !aliasField(k) {
				return nil, invalid()
			}
		}
		if p, ok := meta["proxy_url"]; ok && p != str(m, "proxy_url") {
			return nil, invalid()
		}
	}
	if err := validate(m); err != nil {
		return nil, err
	}
	if m["disabled"] == true {
		return nil, invalid()
	}
	return m, nil
}
func Resolve(metadata map[string]any, attributes map[string]string, storage []byte) (aeon.Credential, error) {
	return ResolveSelected(context.Background(), nil, metadata, attributes, storage)
}
func parse(r pluginapi.AuthParseRequest) (any, error) {
	if r.Provider != "" && r.Provider != provider {
		return pluginapi.AuthParseResponse{}, nil
	}
	m, e := doc(r.RawJSON)
	if e != nil {
		if r.Provider == "" {
			return pluginapi.AuthParseResponse{}, nil
		}
		return nil, e
	}
	if m["type"] != provider {
		return pluginapi.AuthParseResponse{}, nil
	}
	if e = validate(m); e != nil {
		return nil, e
	}
	if r.FileName == "" {
		return nil, malformed()
	}
	// CPA merges refresh changes from Metadata and may persist metadata alone.
	// Keep the two durable representations in sync; never put tokens in attributes.
	return pluginapi.AuthParseResponse{Handled: true, Auth: pluginapi.AuthData{Provider: provider, ID: r.FileName, FileName: r.FileName, Label: str(m, "label"), Prefix: str(m, "prefix"), ProxyURL: str(m, "proxy_url"), Disabled: m["disabled"] == true, StorageJSON: r.RawJSON, Metadata: m}}, nil
}

func Handle(ctx context.Context, method string, b []byte, t aeon.Transport, endpoint string) (any, error) {
	if len(b) > 4*maxDocument {
		return nil, malformed()
	}
	switch method {
	case pluginabi.MethodAuthParse:
		var r pluginapi.AuthParseRequest
		if json.Unmarshal(b, &r) != nil {
			return nil, malformed()
		}
		return parse(r)
	case pluginabi.MethodAuthRefresh:
		var r pluginapi.AuthRefreshRequest
		if json.Unmarshal(b, &r) != nil {
			return nil, malformed()
		}
		if r.AuthProvider != provider {
			return nil, invalid()
		}
		return refresh(ctx, r, t, endpoint)
	case pluginabi.MethodAuthLoginStart, pluginabi.MethodAuthLoginPoll:
		return nil, aeon.Fail(400, "unsupported", "import a codex-aeon auth file; interactive login is unsupported")
	case pluginabi.MethodModelStatic:
		return pluginapi.ModelResponse{Provider: provider, Models: []pluginapi.ModelInfo{}}, nil
	case pluginabi.MethodQuotaDescribe:
		return pluginapi.QuotaDescribeResponse{SupportedProviders: []string{provider}, DisplayName: "Codex Aeon"}, nil
	case pluginabi.MethodQuotaReset:
		return nil, aeon.Fail(501, "unsupported", "Aeon quota is read-only")
	case pluginabi.MethodModelForAuth:
		var r pluginapi.AuthModelRequest
		if json.Unmarshal(b, &r) != nil {
			return nil, malformed()
		}
		if r.AuthProvider != provider {
			return nil, invalid()
		}
		c, e := ResolveSelected(ctx, t, r.Metadata, r.Attributes, r.StorageJSON)
		if e != nil {
			return nil, e
		}
		return models(ctx, aeon.Client{Transport: t, Endpoint: endpoint, Credential: c})
	case pluginabi.MethodQuotaFetch:
		var r pluginapi.QuotaFetchRequest
		if json.Unmarshal(b, &r) != nil {
			return nil, malformed()
		}
		if r.Provider != provider {
			return nil, invalid()
		}
		c, e := ResolveSelected(ctx, t, r.Metadata, r.Attributes, r.StorageJSON)
		if e != nil {
			return nil, e
		}
		return quota(ctx, aeon.Client{Transport: t, Endpoint: endpoint, Credential: c})
	default:
		return nil, aeon.Fail(400, "unknown_method", "unknown accounts method")
	}
}
