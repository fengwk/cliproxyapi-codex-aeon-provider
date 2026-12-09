package accounts_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/provider"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const idx = "0123456789abcdef"

func TestReferenceRPC(t *testing.T) {
	alias := map[string]any{"type": "codex-aeon", "codex_auth_index": idx, "proxy_url": ""}
	rt := map[string]any{"auth_index": idx, "type": "codex", "provider": "codex", "status": "active", "account_type": "oauth", "source": "file", "path": "/synthetic/a.json", "id": "a.json", "name": "a.json"}
	native := map[string]any{"type": "codex", "access_token": "test-one", "account_id": "test-acct", "refresh_token": "never-export", "proxy_url": "", "priority": "9", "expired": "2099-01-01T00:00:00Z"}
	physical := map[string]any{"auth_index": idx, "name": "a.json", "path": "/synthetic/a.json", "json": native}
	var calls []string
	manager := provider.NewManager(provider.NewBridge(func(method string, b []byte) ([]byte, error) {
		calls = append(calls, method)
		var result any
		switch method {
		case "host.auth.get_runtime", "host.auth.get":
			if string(b) != `{"auth_index":"0123456789abcdef"}` {
				t.Fatal("unexpected index request")
			}
			if method == "host.auth.get" {
				result = physical
			} else {
				result = map[string]any{"auth": rt}
			}
		case pluginabi.MethodHostHTTPOperationOpen:
			result = map[string]string{"operation_id": "op"}
		case pluginabi.MethodHostHTTPDo:
			var req struct {
				Headers http.Header
				Body    []byte
			}
			if json.Unmarshal(b, &req) != nil || req.Headers.Get("Authorization") != "Bearer "+native["access_token"].(string) || req.Headers.Get("ChatGPT-Account-Id") != "test-acct" {
				t.Fatal("incorrect selected bearer")
			}
			body := `{"data":{"values":[]}}`
			if strings.Contains(string(req.Body), "ReadAccountRateLimits") {
				body = `{"rateLimits":{}}`
			}
			result = map[string]any{"status_code": 200, "body": []byte(body)}
		default:
			t.Fatal("unexpected callback", method)
		}
		return json.Marshal(map[string]any{"ok": true, "result": result})
	}))
	call := func(method string, req any, want bool) json.RawMessage {
		t.Helper()
		b, e := json.Marshal(req)
		if e != nil {
			t.Fatal(e)
		}
		out, e := manager.HandleCall(method, b)
		var env pluginabi.Envelope
		if e != nil || json.Unmarshal(out, &env) != nil || env.OK != want || strings.Contains(string(out), "never-export") {
			t.Fatal("unexpected response to", method)
		}
		return env.Result
	}
	call("plugin.register", map[string][]byte{"config_yaml": []byte("loopback-test-endpoint: http://127.0.0.1:1/grpc")}, true)
	b, _ := json.Marshal(alias)
	parsed := call("auth.parse", pluginapi.AuthParseRequest{FileName: "alias.json", RawJSON: b}, true)
	var auth pluginapi.AuthParseResponse
	if json.Unmarshal(parsed, &auth) != nil || !auth.Handled || string(auth.Auth.StorageJSON) != string(b) {
		t.Fatal("alias changed on import")
	}
	ack := call("auth.refresh", pluginapi.AuthRefreshRequest{AuthProvider: "codex-aeon", StorageJSON: b}, true)
	var refreshed pluginapi.AuthRefreshResponse
	if json.Unmarshal(ack, &refreshed) != nil || !refreshed.NextRefreshAfter.After(time.Now()) || len(calls) != 0 {
		t.Fatal("parse/refresh must stay local")
	}
	models := pluginapi.AuthModelRequest{AuthProvider: "codex-aeon", StorageJSON: b}
	call("model.for_auth", models, true)
	native["access_token"] = "test-two"
	call("quota.fetch", pluginapi.QuotaFetchRequest{Provider: "codex-aeon", StorageJSON: b}, true)
	want := []string{"host.auth.get_runtime", "host.auth.get", pluginabi.MethodHostHTTPOperationOpen, pluginabi.MethodHostHTTPDo}
	if !slices.Equal(calls, append(slices.Clone(want), want...)) {
		t.Fatal("unexpected lookup order")
	}
	for _, tc := range []struct {
		name string
		m    map[string]any
		k    string
		v    any
		n    int
	}{
		{"runtime index", rt, "auth_index", "other", 1},
		{"disabled", rt, "disabled", true, 1},
		{"unavailable", rt, "unavailable", true, 1},
		{"memory", rt, "source", "memory", 1},
		{"runtime only", rt, "runtime_only", true, 1},
		{"api key", rt, "account_type", "api_key", 1},
		{"foreign", rt, "provider", "foreign", 1},
		{"runtime base", rt, "base_url", "https://example.invalid", 1},
		{"identity", physical, "name", "different.json", 2},
		{"path", physical, "path", "/other/a.json", 2},
		{"physical index", physical, "auth_index", "other", 2},
		{"recursive", native, "codex_auth_index", idx, 2},
		{"foreign file", native, "type", "other", 2},
		{"expired", native, "expired", "2000-01-01T00:00:00Z", 2},
		{"source disabled", native, "disabled", true, 2},
		{"proxy mismatch", native, "proxy_url", "http://example.invalid", 2},
		{"malformed priority", native, "priority", map[string]string{}, 2},
		{"source policy", native, "headers", map[string]string{}, 2},
		{"nested credential", native, "use_siwc", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, ok := tc.m[tc.k]
			tc.m[tc.k] = tc.v
			defer func() {
				if ok {
					tc.m[tc.k] = old
				} else {
					delete(tc.m, tc.k)
				}
			}()
			calls = nil
			call("model.for_auth", models, false)
			if !slices.Equal(calls, want[:tc.n]) {
				t.Fatal("unexpected callback after rejection")
			}
		})
	}
	for _, bad := range []string{"", strings.ToUpper(idx), idx + "0", " " + idx} {
		alias["codex_auth_index"] = bad
		raw, _ := json.Marshal(alias)
		calls = nil
		call("model.for_auth", pluginapi.AuthModelRequest{AuthProvider: "codex-aeon", StorageJSON: raw}, false)
		if len(calls) != 0 {
			t.Fatal("invalid index reached host")
		}
	}
	alias["codex_auth_index"] = idx
	for _, k := range []string{"access_token", "refresh_token", "account_id", "expired", "id_token"} {
		alias[k] = "test-value"
		mixed, _ := json.Marshal(alias)
		delete(alias, k)
		calls = nil
		call("auth.refresh", pluginapi.AuthRefreshRequest{AuthProvider: "codex-aeon", StorageJSON: mixed}, false)
		if len(calls) != 0 {
			t.Fatal("mixed reference used a callback")
		}
	}
}
