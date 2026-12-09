package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Keep only fingerprints of in-flight grants, not long-lived credential state.
var rotating sync.Map

func refresh(ctx context.Context, r pluginapi.AuthRefreshRequest, t aeon.Transport, endpoint string) (any, error) {
	m, err := selected(r.Metadata, r.Attributes, r.StorageJSON)
	if err != nil {
		return nil, err
	}
	if _, alias := m[refKey]; alias {
		// CPA retains all current auth fields when the update is empty.
		return pluginapi.AuthRefreshResponse{NextRefreshAfter: time.Now().UTC().Add(24 * time.Hour)}, nil
	}
	m = maps.Clone(m)
	token := str(m, "refresh_token")
	if token == "" {
		return nil, aeon.Fail(401, "auth_failure", "access-only credential cannot be refreshed; import a new token")
	}
	if endpoint != "" && endpoint != aeon.DefaultEndpoint {
		return nil, aeon.Fail(400, "unsupported", "OAuth refresh disabled in test mode")
	}
	if t == nil {
		return nil, aeon.Fail(503, "unavailable", "host transport unavailable")
	}
	key := sha256.Sum256([]byte(token))
	if _, busy := rotating.LoadOrStore(key, true); busy {
		return nil, aeon.Fail(409, "refresh_busy", "credential refresh already in progress")
	}
	defer rotating.Delete(key)
	body, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "client_id": "app_EMoamEEZ73f0CkXaXp7hrann", "refresh_token": token})
	resp, err := t.Do(ctx, http.MethodPost, "https://auth.openai.com/oauth/token", http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, body, false)
	if err != nil {
		return nil, aeon.Fail(502, "upstream_error", "Aeon token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 400 || resp.StatusCode == 401 {
			return nil, aeon.Fail(401, "auth_failure", "Aeon token exchange rejected")
		}
		return nil, aeon.Fail(502, "upstream_error", "Aeon token exchange unavailable")
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	var next struct {
		Access  string  `json:"access_token"`
		Refresh *string `json:"refresh_token"`
		Expires int64   `json:"expires_in"`
	}
	if e != nil || len(raw) > maxDocument || json.Unmarshal(raw, &next) != nil || !safe(next.Access) || (next.Refresh != nil && !safe(*next.Refresh)) {
		return nil, aeon.Fail(502, "upstream_error", "invalid Aeon token response")
	}
	m["access_token"] = next.Access
	if next.Refresh != nil {
		m["refresh_token"] = *next.Refresh
	}
	now := time.Now().UTC()
	m["last_refresh"] = now.Format(time.RFC3339)
	delete(m, "expired")
	if next.Expires > 0 && next.Expires <= int64((1<<63-1)/time.Second) {
		m["expired"] = now.Add(time.Duration(next.Expires) * time.Second).Format(time.RFC3339)
	}
	data, e := json.Marshal(m)
	if e != nil {
		return nil, invalid()
	}
	return pluginapi.AuthRefreshResponse{Auth: pluginapi.AuthData{Provider: provider, ID: r.AuthID, Metadata: m, StorageJSON: data}}, nil
}
