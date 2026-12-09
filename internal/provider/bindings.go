package provider

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/accounts"
	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Apart from the displayed credential filename, never expose identity data, tokens, paths or raw host errors.
type consoleSource struct {
	Name  string `json:"name"`
	Index string `json:"index"`
	Issue string `json:"issue,omitempty"`
}
type consoleBinding struct {
	Name        string `json:"name"`
	Index       string `json:"index"`
	SourceIndex string `json:"source_index,omitempty"`
	Disabled    bool   `json:"disabled"`
	Manageable  bool   `json:"manageable"` // safe target for CPA's native status and models routes
}
type consoleInventory struct {
	Sources    []consoleSource  `json:"sources"`
	Bindings   []consoleBinding `json:"bindings"`
	Incomplete bool             `json:"incomplete,omitempty"`
	names      map[string]bool
}

func consoleFilename(s string) bool {
	return len(s) <= 255 && filepath.IsLocal(s) && filepath.Base(s) == s && !strings.ContainsAny(s, "/\\") &&
		strings.HasSuffix(strings.ToLower(s), ".json") && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) == -1
}

func (m *Manager) bindingInventory(ctx context.Context, t transport) (consoleInventory, error) {
	out := consoleInventory{Sources: []consoleSource{}, Bindings: []consoleBinding{}, names: map[string]bool{}}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	var listing struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := m.bridge.invoke(pluginabi.MethodHostAuthList, struct{}{}, &listing); err != nil {
		return out, err
	}
	for _, e := range listing.Files {
		out.names[strings.ToLower(e.Name)] = true
		if e.Type == "codex" && e.Provider == "codex" && e.Source == "file" && consoleFilename(e.Name) {
			out.Sources = append(out.Sources, consoleSource{e.Name, e.AuthIndex, accounts.SourceProblem(e)})
		}
		if e.Type != aeon.ProviderID || e.Provider != aeon.ProviderID {
			continue
		}
		b := consoleBinding{Name: "(无法识别的绑定)", Disabled: e.Disabled || e.Status == "disabled"}
		if consoleFilename(e.Name) {
			b.Name = e.Name
			if e.Source == "file" && !e.RuntimeOnly && e.AuthIndex != "" && e.Size <= 1<<20 && filepath.IsAbs(e.Path) && filepath.Base(e.Path) == e.Name {
				// Manual v0.1.0 bindings can have any filename. Read only the Aeon references,
				// not all native Codex documents, to identify the source and prevent duplicates.
				file, err := t.AuthFile(ctx, e.AuthIndex)
				if err == nil && file.AuthIndex == e.AuthIndex && file.Name == e.Name && file.Path == e.Path {
					idx, disabled := accounts.BindingStatus(file.JSON)
					b.SourceIndex = idx
					b.Disabled = b.Disabled || disabled
					b.Index = e.AuthIndex
					b.Manageable = b.SourceIndex != "" && e.ID == e.Name
				}
			}
		}
		if b.SourceIndex == "" {
			out.Incomplete = true
		}
		out.Bindings = append(out.Bindings, b)
	}
	return out, ctx.Err()
}

func parseSourceSelection(body []byte) (string, bool) {
	// Accept exactly one string index. No client-supplied filename, credential or destination.
	if len(body) > 256 || !json.Valid(body) {
		return "", false
	}
	d := json.NewDecoder(bytes.NewReader(body))
	open, _ := d.Token()
	if open != json.Delim('{') {
		return "", false
	}
	key, _ := d.Token()
	var index string
	if key != "source_index" || d.Decode(&index) != nil || d.More() || len(index) != 16 || strings.ToLower(index) != index {
		return "", false
	}
	_, err := hex.DecodeString(index)
	return index, err == nil
}

// This explicit diagnostic never changes a credential, runs inference or registers models.
func (m *Manager) checkBoundModels(ctx context.Context, t transport, endpoint string, body []byte) (pluginapi.ManagementResponse, error) {
	idx, ok := parseSourceSelection(body)
	if !ok {
		return consoleError(400, "invalid_selection")
	}
	view, err := m.bindingInventory(ctx, t)
	if err != nil {
		return consoleError(502, "inventory_failed")
	}
	for _, b := range view.Bindings {
		if b.SourceIndex != idx || b.Disabled {
			continue
		}
		cred, err := accounts.ResolveSelected(ctx, t, map[string]any{"type": aeon.ProviderID, "codex_auth_index": idx}, nil, nil)
		if err != nil {
			return consoleError(http.StatusUnprocessableEntity, accounts.SelectionProblem(err))
		}
		live, err := accounts.DiscoverModels(ctx, aeon.Client{Transport: t, Endpoint: endpoint, Credential: cred})
		if err != nil {
			return consoleJSON(502, map[string]any{"error": "discovery_failed", "upstream_status": aeon.WireError(err).HTTPStatus})
		}
		return consoleJSON(200, map[string]int{"live_model_count": len(live.Models)})
	}
	return consoleError(409, "no_active_binding")
}

func (m *Manager) bindSource(ctx context.Context, t transport, body []byte) (pluginapi.ManagementResponse, error) {
	index, ok := parseSourceSelection(body)
	if !ok {
		return consoleError(http.StatusBadRequest, "invalid_selection")
	}
	m.bindMu.Lock()
	defer m.bindMu.Unlock()
	view, err := m.bindingInventory(ctx, t)
	if err != nil {
		return consoleError(http.StatusBadGateway, "inventory_failed")
	}
	var matches int
	var issue string
	for _, s := range view.Sources {
		if s.Index == index {
			matches++
			issue = s.Issue
		}
	}
	if matches != 1 {
		return consoleError(http.StatusNotFound, "source_missing")
	}
	for _, b := range view.Bindings {
		if b.SourceIndex == index {
			// Existing manual, disabled or customized records must not be rewritten or re-enabled.
			return consoleJSON(http.StatusOK, map[string]any{"name": b.Name, "created": false})
		}
	}
	if issue != "" {
		return consoleError(http.StatusUnprocessableEntity, issue)
	}
	if view.Incomplete {
		return consoleError(http.StatusConflict, "incomplete_inventory")
	}
	alias, err := json.Marshal(map[string]string{"type": aeon.ProviderID, "codex_auth_index": index})
	if err != nil {
		return pluginapi.ManagementResponse{}, err
	}
	// Reuse execution's full selected-credential policy before any write. This is a
	// local eligibility check, not a vendor login or a guarantee of model access.
	if _, err = accounts.ResolveSelected(ctx, t, nil, nil, alias); err != nil {
		return consoleError(http.StatusUnprocessableEntity, accounts.SelectionProblem(err))
	}
	// host.auth.save is an upsert. Never accept a target path or derive one from
	// the source filename; use a fresh name and also reject any listed collision.
	if ctx.Err() != nil {
		return consoleError(http.StatusServiceUnavailable, "inventory_failed")
	}
	name := "aeon-" + uuid.NewString() + ".json"
	if view.names[name] {
		return consoleError(http.StatusConflict, "filename_conflict")
	}
	var saved pluginapi.HostAuthSaveResponse
	if err = m.bridge.invoke(pluginabi.MethodHostAuthSave, pluginapi.HostAuthSaveRequest{Name: name, JSON: alias}, &saved); err != nil || saved.Name != name {
		return consoleError(http.StatusBadGateway, "save_unconfirmed")
	}
	return consoleJSON(http.StatusCreated, map[string]any{"name": name, "created": true})
}
