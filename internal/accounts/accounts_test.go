package accounts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fake func(string, string, http.Header, []byte) string

func (f fake) Do(_ context.Context, m, u string, h http.Header, b []byte, _ bool) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f(m, u, h, b)))}, nil
}
func wire(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestRefreshPersistenceAndExclusion(t *testing.T) {
	raw := []byte(`{"type":"codex-aeon","access_token":"test-old","refresh_token":"test-grant","account_id":"a","custom":{"keep":42}}`)
	v, e := Handle(t.Context(), pluginabi.MethodAuthParse, wire(t, pluginapi.AuthParseRequest{FileName: "a.json", RawJSON: raw}), nil, "")
	if e != nil {
		t.Fatal(e)
	}
	a := v.(pluginapi.AuthParseResponse).Auth
	req := wire(t, pluginapi.AuthRefreshRequest{AuthID: a.ID, AuthProvider: a.Provider, Metadata: a.Metadata, StorageJSON: a.StorageJSON})
	entered, release := make(chan struct{}), make(chan struct{})
	tport := fake(func(method, url string, h http.Header, b []byte) string {
		if method != "POST" || url != "https://auth.openai.com/oauth/token" || h.Get("Content-Type") != "application/json" {
			t.Error("wrong exchange destination or format")
		}
		var grant map[string]string
		if json.Unmarshal(b, &grant) != nil || grant["refresh_token"] != "test-grant" || grant["grant_type"] != "refresh_token" {
			t.Error("wrong grant")
		}
		close(entered)
		<-release
		return `{"access_token":"test-new","refresh_token":"test-rotated","expires_in":3600}`
	})
	type result struct {
		v any
		e error
	}
	done := make(chan result, 1)
	go func() { v, e := Handle(t.Context(), pluginabi.MethodAuthRefresh, req, tport, ""); done <- result{v, e} }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("refresh returned without starting the exchange")
	}
	_, e = Handle(t.Context(), pluginabi.MethodAuthRefresh, req, fake(func(string, string, http.Header, []byte) string { t.Error("duplicate exchange"); return "{}" }), "")
	close(release)
	if e == nil {
		t.Error("concurrent rotation accepted")
	}
	got := <-done
	if got.e != nil {
		t.Fatal(got.e)
	}
	updated := got.v.(pluginapi.AuthRefreshResponse).Auth
	// Exercise reload from both CPA save representations, not just the RPC result.
	for _, saved := range [][]byte{updated.StorageJSON, wire(t, updated.Metadata)} {
		v, e = parse(pluginapi.AuthParseRequest{FileName: a.FileName, RawJSON: saved})
		if e != nil {
			t.Fatal(e)
		}
		m := v.(pluginapi.AuthParseResponse).Auth.Metadata
		if m["access_token"] != "test-new" || m["refresh_token"] != "test-rotated" || m["account_id"] != "a" || str(m, "expired") == "" || string(wire(t, m["custom"])) != `{"keep":42}` {
			t.Fatal("reload lost rotation or non-token fields")
		}
	}
}

func TestSelectedDiscovery(t *testing.T) {
	for _, id := range []string{"one", "two"} {
		m := map[string]any{"type": provider, "access_token": "test-" + id, "account_id": id}
		f := fake(func(method, url string, h http.Header, b []byte) string {
			if h.Get("Authorization") != "Bearer test-"+id || h.Get("ChatGPT-Account-Id") != id {
				t.Error("wrong selected credential")
			}
			var rpc struct{ Method string }
			if json.Unmarshal(b, &rpc) != nil {
				t.Fatal("bad RPC")
			}
			switch rpc.Method {
			case aeon.Discovery + "ListModels":
				return `{"data":{"values":[{"id":"` + id + `","inputModalities":{"values":["INPUT_MODALITY_IMAGE","INPUT_MODALITY_TEXT"]}},{"id":"hidden","hidden":true}]}}`
			case aeon.Discovery + "ReadAccountRateLimits":
				return `{"rateLimits":{"primary":{"usedPercent":"12","resetsAt":"1796766497"}}}`
			default:
				t.Fatal("wrong discovery method")
				return ""
			}
		})
		v, e := Handle(t.Context(), pluginabi.MethodModelForAuth, wire(t, pluginapi.AuthModelRequest{AuthProvider: provider, Metadata: m}), f, "http://localhost")
		if e != nil {
			t.Fatal(e)
		}
		list := v.(pluginapi.ModelResponse).Models
		if len(list) != 1 || list[0].ID != provider+"/"+id || strings.Join(list[0].SupportedInputModalities, ",") != "text" {
			t.Fatal("unexpected published catalog")
		}
		v, e = Handle(t.Context(), "quota.fetch", wire(t, pluginapi.QuotaFetchRequest{Provider: provider, Metadata: m}), f, "http://localhost")
		if e != nil {
			t.Fatal(e)
		}
		if b := v.(pluginapi.QuotaFetchResponse).Groups[0].Buckets[0]; b.RemainingFraction != 0.88 || b.ResetTime == "" {
			t.Fatal("invalid quota projection")
		}
	}
}
func TestNoUnownedExchange(t *testing.T) {
	for _, tc := range []struct{ raw, endpoint string }{
		{`{"type":"codex","access_token":"test-x","refresh_token":"test-y"}`, ""},
		{`{"type":"codex-aeon","tokens":{"access_token":"test-x","refresh_token":"test-y"}}`, ""},
		{`{"type":"codex-aeon","access_token":"test-x"}`, ""},
		{`{"type":"codex-aeon","access_token":"test-x","refresh_token":"test-y","disabled":true}`, ""},
		{`{"type":"codex-aeon","access_token":"test-x","refresh_token":"test-y"}`, "http://localhost"},
	} {
		never := fake(func(string, string, http.Header, []byte) string { t.Fatal("unexpected exchange"); return "" })
		_, err := Handle(t.Context(), "auth.refresh", wire(t, pluginapi.AuthRefreshRequest{AuthProvider: provider, StorageJSON: []byte(tc.raw)}), never, tc.endpoint)
		if err == nil || strings.Contains(err.Error(), "test-") {
			t.Fatal("expected sanitized rejection")
		}
	}
}
