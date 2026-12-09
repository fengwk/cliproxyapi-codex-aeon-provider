package accounts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fake func(string, string, http.Header, []byte) string

func (f fake) Do(_ context.Context, m, u string, h http.Header, b []byte, _ bool) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f(m, u, h, b)))}, nil
}

// The alias lookup is tested separately. Here the selected credential, never a
// fallback credential, must drive both the model catalog and the quota projection.
func TestSelectedDiscovery(t *testing.T) {
	for _, id := range []string{"one", "two"} {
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
				return `{"data":{"values":[{"id":"` + id + `","inputModalities":{"values":["INPUT_MODALITY_IMAGE","INPUT_MODALITY_TEXT"]},"supportedReasoningEfforts":{"values":[{"reasoningEffort":"high"}]}},{"id":"image-only","outputModalities":{"values":["OUTPUT_MODALITY_IMAGE"]}},{"id":"hidden","hidden":true}]}}`
			case aeon.Discovery + "ReadAccountRateLimits":
				return `{"rateLimits":{"primary":{"usedPercent":"12","resetsAt":"1796766497"}}}`
			default:
				t.Fatal("wrong discovery method")
				return ""
			}
		})
		c := aeon.Client{Endpoint: "http://localhost", Credential: aeon.Credential{AccessToken: "test-" + id, AccountID: id}, Transport: f}
		v, e := models(t.Context(), c)
		if e != nil {
			t.Fatal(e)
		}
		list := v.(pluginapi.ModelResponse).Models
		if len(list) != 1 || list[0].ID != provider+"/"+id || strings.Join(list[0].SupportedInputModalities, ",") != "text" || list[0].Thinking == nil || strings.Join(list[0].Thinking.Levels, ",") != "high" {
			t.Fatal("unexpected published catalog")
		}
		v, e = quota(t.Context(), c)
		if e != nil {
			t.Fatal(e)
		}
		if b := v.(pluginapi.QuotaFetchResponse).Groups[0].Buckets[0]; b.RemainingFraction != 0.88 || b.ResetTime == "" {
			t.Fatal("invalid quota projection")
		}
	}
}
