package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const refKey = "codex_auth_index"

var indexSyntax = regexp.MustCompile("^[0-9a-f]{16}$")

func aliasField(k string) bool {
	switch k {
	case "type", refKey, "disabled", "label", "prefix", "proxy_url", "priority", "weight", "note", "oauth_provider":
		return true
	}
	return false
}
func validateAlias(m map[string]any) error {
	if m["type"] != provider || !indexSyntax.MatchString(str(m, refKey)) {
		return invalid()
	}
	for k, v := range m {
		if !aliasField(k) {
			return invalid()
		}
		switch k {
		case "disabled":
			if _, ok := v.(bool); !ok {
				return invalid()
			}
		case "oauth_provider":
			if v != provider {
				return invalid()
			}
		case "proxy_url":
			if v != "" {
				return invalid()
			}
		case "prefix", "label", "note":
			if _, ok := v.(string); !ok {
				return invalid()
			}
		}
	}
	return nil
}

type sourceLookup interface {
	CodexRuntime(context.Context, string) (pluginapi.HostAuthFileEntry, error)
	CodexFile(context.Context, string) (pluginapi.HostAuthGetResponse, error)
}

// ResolveSelected consults only the selected host auth, never inference payload or headers.
func ResolveSelected(ctx context.Context, t aeon.Transport, meta map[string]any, attr map[string]string, storage []byte) (aeon.Credential, error) {
	var none aeon.Credential
	m, err := selected(meta, attr, storage)
	if err != nil {
		return none, err
	}
	idx := str(m, refKey)
	lookup, ok := t.(sourceLookup)
	if !ok || ctx.Err() != nil {
		return none, invalid()
	}
	rt, err := lookup.CodexRuntime(ctx, idx)
	if err != nil || rt.AuthIndex != idx || rt.Type != "codex" || rt.Provider != "codex" || rt.AccountType != "oauth" || rt.Status != "active" || rt.Disabled || rt.Unavailable || rt.RuntimeOnly || rt.Source != "file" || rt.BaseURL != "" || rt.Websockets || rt.NextRetryAfter.After(time.Now()) || rt.Size > maxDocument {
		return none, invalid()
	}
	if !filepath.IsAbs(rt.Path) || !filepath.IsLocal(rt.ID) || filepath.Clean(rt.ID) != rt.ID || !strings.HasSuffix(rt.Path, string(filepath.Separator)+rt.ID) || filepath.Base(rt.ID) != rt.Name || filepath.Base(rt.Path) != rt.Name || !strings.HasSuffix(strings.ToLower(rt.Name), ".json") || ctx.Err() != nil {
		return none, invalid()
	}
	file, err := lookup.CodexFile(ctx, idx)
	if err != nil || file.AuthIndex != idx || file.Name != rt.Name || file.Path != rt.Path || ctx.Err() != nil {
		return none, invalid()
	}
	native, err := doc(file.JSON)
	if err != nil || native["type"] != "codex" {
		return none, invalid()
	}
	// Only the standard outer OAuth partition is supported. Unknown file policy
	// cannot safely be replayed through the alias-bound HTTP callback.
	for k, v := range native {
		switch k {
		case "type", "access_token", "account_id", "email", "expired", "expires_at", "refresh_token", "id_token", "last_refresh", "plan_type", "proxy_url":
			if _, ok := v.(string); !ok {
				return none, invalid()
			}
		case "disabled", "unavailable", "runtime_only", "use_siwc", "requires_sign_in":
			if v != false {
				return none, invalid()
			}
		default:
			return none, invalid()
		}
	}
	// The native HTTP callback is not a lease on the source credential's transport.
	// Do not promise a per-account proxy even if the binding repeats its URL.
	if str(native, "proxy_url") != "" {
		return none, aeon.Fail(403, "auth_failure", "a Codex credential with a dedicated proxy cannot be used through the shared Aeon transport")
	}
	email := str(native, "email")
	if rt.Email != email || rt.Account != email {
		return none, invalid()
	}
	for _, k := range []string{"expired", "expires_at"} {
		if value := str(native, k); value != "" {
			ts, e := time.Parse(time.RFC3339, value)
			if e != nil || !ts.After(time.Now()) {
				return none, invalid()
			}
		}
	}
	tok, acct := str(native, "access_token"), str(native, "account_id")
	if !safe(tok) || (acct != "" && !safe(acct)) {
		return none, invalid()
	}
	// A verified upstream call still authenticates the bearer. These claims narrow
	// acceptance and identify the owner, never grant access. Scope opaque credentials
	// to the token itself; avoid retaining a bearer in the continuation cache.
	identity := "token:" + tok
	if parts := strings.Split(tok, "."); len(parts) == 3 {
		payload, e := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Exp  int64
			Sub  string `json:"sub"`
			Auth struct {
				Account string `json:"chatgpt_account_id"`
				User    string `json:"chatgpt_user_id"`
			} `json:"https://api.openai.com/auth"`
		}
		if e != nil || json.Unmarshal(payload, &claims) != nil || claims.Exp <= time.Now().Unix() || (acct != "" && claims.Auth.Account != "" && acct != claims.Auth.Account) {
			return none, invalid()
		}
		if acct == "" && safe(claims.Auth.Account) {
			acct = claims.Auth.Account
		}
		user := claims.Auth.User
		if user == "" {
			user = claims.Sub
		}
		if acct != "" && safe(user) {
			identity = "user:" + user
		}
	} else if str(native, "expired") == "" && str(native, "expires_at") == "" {
		// An opaque bearer has no independently inspectable expiry.
		return none, invalid()
	}
	key := sha256.Sum256([]byte(idx + "\x00" + acct + "\x00" + identity))
	return aeon.Credential{AccessToken: tok, AccountID: acct, PrincipalKey: hex.EncodeToString(key[:]), SourceAuthIndex: idx}, nil
}
