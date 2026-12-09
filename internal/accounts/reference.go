package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strconv"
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

// BindingStatus projects the validated, non-secret fields needed by the management page.
func BindingStatus(raw []byte) (sourceIndex string, disabled bool) {
	m, err := doc(raw)
	if err != nil || validateAlias(m) != nil {
		return "", false
	}
	return str(m, refKey), m["disabled"] == true
}

// Report actionable reasons to the manager without changing inference's auth_failure wire contract.
type selectionIssue struct {
	error
	reason string
}

func (e selectionIssue) Unwrap() error { return e.error }

// SelectionProblem returns only a fixed, public diagnosis, never the native document or a host error.
func SelectionProblem(err error) string {
	var issue selectionIssue
	if errors.As(err, &issue) {
		return issue.reason
	}
	return "auth_failure"
}

// SourceProblem checks only host-owned metadata. A list request never needs to open a native credential.
func SourceProblem(rt pluginapi.HostAuthFileEntry) string {
	switch {
	case rt.Type != "codex" || rt.Provider != "codex" || rt.AccountType != "oauth" || rt.RuntimeOnly || rt.Source != "file":
		return "not_file_oauth"
	case rt.Disabled || rt.Status == "disabled":
		return "source_disabled"
	case rt.Status != "active" || rt.Unavailable || rt.NextRetryAfter.After(time.Now()):
		return "source_unavailable"
	case rt.BaseURL != "" || rt.Websockets:
		return "source_transport"
	case !indexSyntax.MatchString(rt.AuthIndex) || rt.Size > maxDocument || !filepath.IsAbs(rt.Path) || !filepath.IsLocal(rt.ID) || filepath.Clean(rt.ID) != rt.ID ||
		!strings.HasSuffix(rt.Path, string(filepath.Separator)+rt.ID) || filepath.Base(rt.ID) != rt.Name || filepath.Base(rt.Path) != rt.Name || !strings.HasSuffix(strings.ToLower(rt.Name), ".json"):
		return "invalid_source"
	default:
		return ""
	}
}

type sourceLookup interface {
	CodexRuntime(context.Context, string) (pluginapi.HostAuthFileEntry, error)
	AuthFile(context.Context, string) (pluginapi.HostAuthGetResponse, error)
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
	if err != nil || rt.AuthIndex != idx || ctx.Err() != nil {
		return none, invalid()
	}
	if reason := SourceProblem(rt); reason != "" {
		return none, selectionIssue{invalid(), reason}
	}
	file, err := lookup.AuthFile(ctx, idx)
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
		case "priority":
			// Native priority ranks Codex credentials inside CPA. Aeon bindings
			// have their own routing priority; do not forward or copy this value.
			switch p := v.(type) {
			case json.Number: // CPA decodes native JSON numbers as float64.
				if _, err := p.Float64(); err != nil {
					return none, selectionIssue{invalid(), "source_priority"}
				}
			case string:
				if _, err := strconv.Atoi(strings.TrimSpace(p)); err != nil {
					return none, selectionIssue{invalid(), "source_priority"}
				}
			default:
				return none, selectionIssue{invalid(), "source_priority"}
			}
		case "use_siwc", "siwc":
			if k == "siwc" || v != false {
				return none, selectionIssue{invalid(), "source_siwc"}
			}
		case "disabled", "unavailable", "runtime_only", "requires_sign_in":
			if v != false {
				return none, invalid()
			}
		default:
			return none, selectionIssue{invalid(), "source_policy"}
		}
	}
	// The native HTTP callback is not a lease on the source credential's transport.
	// Do not promise a per-account proxy even if the binding repeats its URL.
	if str(native, "proxy_url") != "" {
		return none, selectionIssue{aeon.Fail(403, "auth_failure", "a Codex credential with a dedicated proxy cannot be used through the shared Aeon transport"), "source_transport"}
	}
	email := str(native, "email")
	if rt.Email != email || rt.Account != email {
		return none, invalid()
	}
	for _, k := range []string{"expired", "expires_at"} {
		if value := str(native, k); value != "" {
			ts, e := time.Parse(time.RFC3339, value)
			if e != nil || !ts.After(time.Now()) {
				return none, selectionIssue{invalid(), "source_expiry"}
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
		if e != nil || json.Unmarshal(payload, &claims) != nil || (acct != "" && claims.Auth.Account != "" && acct != claims.Auth.Account) {
			return none, invalid()
		}
		if claims.Exp <= time.Now().Unix() {
			return none, selectionIssue{invalid(), "source_expiry"}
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
