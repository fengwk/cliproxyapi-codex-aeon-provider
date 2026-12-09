//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const consoleAPI = "/v0/management/plugins/" + pluginID + "/bindings"

func consoleMenu(t *testing.T, h host) string {
	t.Helper()
	status, _, raw, err := h.request("/v8/management/plugins", "", "")
	check(t, err)
	var list struct {
		Plugins []struct {
			ID         string
			Registered bool
			Menus      []struct{ Menu, Path string }
		}
	}
	check(t, json.Unmarshal([]byte(raw), &list))
	for _, p := range list.Plugins {
		if status == 200 && p.Registered && p.ID == pluginID {
			for _, item := range p.Menus {
				if item.Menu == "Codex Aeon · 账号绑定" && item.Path == "/v0/resource/plugins/"+pluginID+"/ui" {
					return item.Path
				}
			}
		}
	}
	t.Fatal("CPA did not publish the Aeon account binding menu")
	return ""
}

func TestBindingConsole(t *testing.T) {
	h := start(t, fakeAeon(t))
	h.models(t, false)
	menu := consoleMenu(t, h)
	res, err := h.client.Get(h.url + menu)
	check(t, err)
	page, err := io.ReadAll(res.Body)
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(page), "绑定到 Aeon") || bytes.Contains(page, []byte("codex-source.json")) {
		t.Fatal("expected a public static page without an account inventory")
	}
	for _, verb := range []string{"GET", "POST"} {
		req, err := http.NewRequest(verb, h.url+consoleAPI, strings.NewReader("{}"))
		check(t, err)
		req.Header.Set("Content-Type", "application/json")
		res, err := h.client.Do(req)
		check(t, err)
		res.Body.Close()
		if res.StatusCode != 401 && res.StatusCode != 403 {
			t.Fatalf("unauthenticated %s bindings: HTTP %d", verb, res.StatusCode)
		}
	}
	status, _, raw, err := h.request(consoleAPI, "", "")
	check(t, err)
	var view struct {
		Sources  []struct{ Name, Index, Issue string }
		Bindings []json.RawMessage
	}
	check(t, json.Unmarshal([]byte(raw), &view))
	if status != 200 || len(view.Sources) != 1 || len(view.Bindings) != 0 || view.Sources[0].Name != "codex-source.json" || view.Sources[0].Issue != "" || len(view.Sources[0].Index) != 16 {
		t.Fatal("expected one eligible Codex source and no Aeon bindings")
	}
	for _, private := range []string{"test-synthetic", "smoke@example.invalid", h.auth} {
		if strings.Contains(raw, private) {
			t.Fatal("inventory disclosed non-display source data")
		}
	}
	idx := view.Sources[0].Index
	selected, _ := json.Marshal(obj{"source_index": idx})
	original := filepath.Join(h.auth, "codex-source.json")
	before, err := os.ReadFile(original)
	check(t, err)
	// A selection is not an import API: the browser cannot specify a destination or a token.
	extra, _ := json.Marshal(obj{"source_index": idx, "name": "codex-source.json"})
	status, _, _, err = h.request(consoleAPI, "", string(extra))
	check(t, err)
	if status != 400 {
		t.Fatalf("unexpected selection field: HTTP %d", status)
	}
	status, _, raw, err = h.request(consoleAPI, "", string(selected))
	check(t, err)
	var saved struct {
		Name    string
		Created bool
	}
	check(t, json.Unmarshal([]byte(raw), &saved))
	if status != 201 || !saved.Created || filepath.Base(saved.Name) != saved.Name || !strings.HasPrefix(saved.Name, "aeon-") {
		t.Fatalf("binding not created: HTTP %d: %s", status, raw)
	}
	alias := filepath.Join(h.auth, saved.Name)
	b, err := os.ReadFile(alias)
	check(t, err)
	var fields map[string]any
	check(t, json.Unmarshal(b, &fields))
	// CPA can persist its own routing hint and enabled state alongside the two-field reference.
	if disabled, ok := fields["disabled"]; ok && disabled != false {
		t.Fatal("new binding was disabled")
	}
	if hint, ok := fields["oauth_provider"]; ok && hint != "codex-aeon" {
		t.Fatal("unexpected CPA routing hint")
	}
	delete(fields, "disabled")
	delete(fields, "oauth_provider")
	if len(fields) != 2 || fields["type"] != "codex-aeon" || fields["codex_auth_index"] != idx {
		t.Fatal("binding contains more than its reference and non-secret routing metadata")
	}
	perms, err := os.Stat(alias)
	check(t, err)
	if perms.Mode().Perm()&0077 != 0 {
		t.Fatal("binding is readable outside its owner")
	}
	status, _, raw, err = h.request(consoleAPI, "", string(selected))
	check(t, err)
	var again struct {
		Name    string
		Created bool
	}
	check(t, json.Unmarshal([]byte(raw), &again))
	if status != 200 || again.Created || again.Name != saved.Name {
		t.Fatalf("second bind was not idempotent: HTTP %d", status)
	}
	after, err := os.ReadFile(original)
	check(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("binding modified the native credential")
	}
	h.models(t, true)
	status, _, raw, err = h.request(consoleAPI+"/check", "", string(selected))
	check(t, err)
	var live struct {
		Count int `json:"live_model_count"`
	}
	check(t, json.Unmarshal([]byte(raw), &live))
	if status != 200 || live.Count != 1 {
		t.Fatalf("on-demand discovery: HTTP %d: %s", status, raw)
	}
}

// Opt in locally to exercise the rendered page, without making a browser a release dependency.
func TestBindingConsoleBrowser(t *testing.T) {
	if os.Getenv("AEON_CONSOLE_BROWSER") != "1" {
		t.Skip("set AEON_CONSOLE_BROWSER=1 to run Chromium with Python Playwright")
	}
	h := start(t, fakeAeon(t))
	h.models(t, false)
	cmd := exec.CommandContext(t.Context(), "python3", "console_browser.py", h.url+consoleMenu(t, h))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}
}
