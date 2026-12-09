package provider

import (
	"context"
	"embed"
	"encoding/json"
	"mime"
	"net/http"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// CPA exposes static resources publicly but applies management authentication to API routes.
const resourceRoot = "/v0/resource/plugins/" + PluginID
const bindingRoute = "/plugins/" + PluginID + "/bindings"
const bindingPath = "/v0/management" + bindingRoute

//go:embed console/ui.html console/ui.css console/ui.js
var consoleAssets embed.FS

func consoleRegistration() any {
	return map[string]any{
		"resources": []pluginapi.ResourceRoute{
			{Path: "/ui", Menu: "Codex Aeon · 账号绑定", Description: "Select an existing CPA Codex login for Aeon."},
			{Path: "/ui.js"}, {Path: "/ui.css"},
		},
		"routes": []pluginapi.ManagementRoute{
			{Method: "GET", Path: bindingRoute, Description: "List local Codex accounts and Aeon bindings."},
			{Method: "POST", Path: bindingRoute, Description: "Bind one administrator-selected Codex account."},
			{Method: "POST", Path: bindingRoute + "/check", Description: "Check cloud model discovery for an existing active binding."},
		},
	}
}

func consoleJSON(status int, value any) (pluginapi.ManagementResponse, error) {
	body, err := json.Marshal(value)
	return pluginapi.ManagementResponse{StatusCode: status, Headers: http.Header{
		"Content-Type": {"application/json; charset=utf-8"}, "Cache-Control": {"no-store"},
		"X-Content-Type-Options": {"nosniff"},
	}, Body: body}, err
}

func consoleError(status int, code string) (pluginapi.ManagementResponse, error) {
	return consoleJSON(status, map[string]string{"error": code})
}

func (m *Manager) handleConsole(ctx context.Context, t transport, endpoint string, raw []byte) (pluginapi.ManagementResponse, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return consoleError(http.StatusBadRequest, "invalid_request")
	}
	switch {
	case req.Path == bindingPath && req.Method == "GET":
		data, err := m.bindingInventory(ctx, t)
		if err != nil {
			return consoleError(http.StatusBadGateway, "inventory_failed")
		}
		return consoleJSON(http.StatusOK, data)
	case (req.Path == bindingPath || req.Path == bindingPath+"/check") && req.Method == "POST":
		contentType, _, _ := mime.ParseMediaType(req.Headers.Get("Content-Type"))
		if contentType != "application/json" {
			return consoleError(http.StatusUnsupportedMediaType, "invalid_request")
		}
		if req.Path == bindingPath+"/check" {
			return m.checkBoundModels(ctx, t, endpoint, req.Body)
		}
		return m.bindSource(ctx, t, req.Body)
	}
	if req.Method != "GET" {
		return consoleError(http.StatusNotFound, "not_found")
	}
	var file, media string
	switch req.Path {
	case resourceRoot + "/ui":
		file, media = "ui.html", "text/html; charset=utf-8"
	case resourceRoot + "/ui.js":
		file, media = "ui.js", "text/javascript; charset=utf-8"
	case resourceRoot + "/ui.css":
		file, media = "ui.css", "text/css; charset=utf-8"
	default:
		return consoleError(http.StatusNotFound, "not_found")
	}
	body, err := consoleAssets.ReadFile("console/" + file)
	if err != nil {
		return pluginapi.ManagementResponse{}, aeon.Fail(500, "console_error", "missing embedded resource")
	}
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Body: body, Headers: http.Header{
		"Content-Type": {media}, "Cache-Control": {"no-store"}, "Referrer-Policy": {"no-referrer"},
		"X-Content-Type-Options":  {"nosniff"},
		"Content-Security-Policy": {"default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"},
	}}, nil
}
