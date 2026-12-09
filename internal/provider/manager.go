package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/accounts"
	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/protocol"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type Manager struct {
	bridge    *Bridge
	lifecycle sync.Mutex
	bindMu    sync.Mutex // serialize admin-side duplicate checks and binding creation
	mu        sync.Mutex
	// Protected by mu. A nil run stops new admissions before waiting on workers.
	run              context.Context
	stop             context.CancelFunc
	closed           bool
	workers          sync.WaitGroup
	endpoint         string
	rejectTranscript bool
	engine           *aeon.Engine
}

func NewManager(b *Bridge) *Manager { return &Manager{bridge: b} }

func (m *Manager) configure(raw []byte) (any, error) {
	var req struct {
		Schema uint32 `json:"schema_version"`
		Config []byte `json:"config_yaml"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &req) != nil {
		return nil, aeon.Fail(400, "invalid_config", "invalid registration request")
	}
	if req.Schema != 0 && req.Schema < pluginabi.SchemaVersion {
		return nil, aeon.Fail(400, "unsupported", "host plugin schema is older than the pinned CPA SDK")
	}
	cfg, err := parseSettings(string(req.Config))
	if err != nil {
		return nil, aeon.Fail(400, "invalid_config", err.Error())
	}
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("plugin is shut down")
	}
	change := m.endpoint != cfg.endpoint || m.rejectTranscript != cfg.rejectTranscript || m.run == nil
	m.rejectTranscript = cfg.rejectTranscript
	m.mu.Unlock()
	if change {
		m.drain(false)
		m.mu.Lock()
		m.run, m.stop = context.WithCancel(context.Background())
		m.endpoint = cfg.endpoint
		m.engine = aeon.NewEngine()
		m.mu.Unlock()
	}
	// Keep Responses direct; CPA converts Chat and Messages using its Codex wire adapters.
	formats := []string{"openai-response", "codex"}
	return map[string]any{
		"schema_version": pluginabi.SchemaVersion,
		"metadata": pluginapi.Metadata{
			Name: "Codex Aeon Provider", Version: Version, Author: "fengwk",
			GitHubRepository: "https://github.com/fengwk/cliproxyapi-codex-aeon-provider",
			ConfigFields: []pluginapi.ConfigField{{Name: "history-mode", Type: pluginapi.ConfigFieldTypeEnum,
				EnumValues: []string{"auto", "native-only"}, Description: "auto permits full history as text in a fresh thread; native-only refuses this fallback."}},
		},
		"capabilities": map[string]any{
			"auth_provider": true, "model_provider": true, "quota_provider": true, "management_api": true,
			"executor": true, "executor_model_scope": string(pluginapi.ExecutorModelScopeOAuth),
			"executor_input_formats": formats, "executor_output_formats": formats,
		},
	}, nil
}

// drain is serialized by lifecycle. No Add is possible while Wait is in progress.
func (m *Manager) drain(final bool) {
	m.mu.Lock()
	stop := m.stop
	m.run = nil
	m.stop = nil
	m.closed = m.closed || final
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	m.workers.Wait()
}

type lease struct {
	ctx              context.Context
	release          func()
	endpoint         string
	rejectTranscript bool
	engine           *aeon.Engine
}

func (m *Manager) begin() (lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil || m.closed {
		return lease{}, aeon.Fail(503, "unavailable", "Aeon provider is not running")
	}
	m.workers.Add(1)
	ctx, cancel := context.WithCancel(m.run)
	return lease{ctx: ctx, release: func() { cancel(); m.workers.Done() }, endpoint: m.endpoint, rejectTranscript: m.rejectTranscript, engine: m.engine}, nil
}

func (m *Manager) HandleCall(method string, raw []byte) ([]byte, error) {
	result, err := m.dispatch(method, raw)
	if err != nil {
		return json.Marshal(map[string]any{"ok": false, "error": aeon.WireError(err)})
	}
	return json.Marshal(map[string]any{"ok": true, "result": result})
}

func (m *Manager) dispatch(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return m.configure(raw)
	case pluginabi.MethodPluginShutdown, pluginabi.MethodPluginQuiesce:
		m.lifecycle.Lock()
		m.drain(method == pluginabi.MethodPluginShutdown)
		m.lifecycle.Unlock()
		return struct{}{}, nil
	case pluginabi.MethodManagementRegister:
		return consoleRegistration(), nil
	case pluginabi.MethodAuthIdentifier:
		return map[string]any{"identifier": aeon.ProviderID, "entries": []map[string]string{
			{"identifier": aeon.ProviderID, "name": "Codex Aeon（请从插件菜单绑定）"},
		}}, nil
	case pluginabi.MethodQuotaIdentifier, pluginabi.MethodExecutorIdentifier:
		return map[string]string{"identifier": aeon.ProviderID}, nil
	case pluginabi.MethodExecutorCountTokens, pluginabi.MethodExecutorHTTPRequest:
		return nil, aeon.Fail(501, pluginabi.ErrorCodeNotImplemented, "this Aeon capability is not implemented")
	}
	l, err := m.begin()
	if err != nil {
		return nil, err
	}
	// A stream transfers ownership of this lease to its pump; all other calls release on return.
	handed := false
	defer func() {
		if !handed {
			l.release()
		}
	}()
	var meta struct {
		Callback string `json:"host_callback_id"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &meta) != nil {
		return nil, aeon.Fail(400, "request_scoped", "malformed plugin request")
	}
	t := transport{b: m.bridge, callback: meta.Callback}
	switch method {
	case pluginabi.MethodManagementHandle:
		return m.handleConsole(l.ctx, t, l.endpoint, raw)
	case pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream:
		var req struct {
			pluginapi.ExecutorRequest
			StreamID string `json:"stream_id"`
		}
		if json.Unmarshal(raw, &req) != nil {
			return nil, aeon.Fail(400, "request_scoped", "invalid execution request")
		}
		p, err := prepare(l.ctx, t, req.ExecutorRequest)
		if err != nil {
			return nil, err
		}
		p.input.RejectTranscript = l.rejectTranscript
		c := aeon.Client{Transport: t, Endpoint: l.endpoint, Credential: p.cred}
		reply := protocol.NewReply(p.format, p.public, p.id)
		if method == pluginabi.MethodExecutorExecuteStream {
			if req.StreamID == "" {
				return nil, aeon.Fail(400, "request_scoped", "missing CPA stream id")
			}
			ready := make(chan error, 1)
			handed = true
			go m.pump(l, c, p, reply, req.StreamID, ready)
			if err := <-ready; err != nil {
				return nil, err
			}
			return map[string]any{"headers": http.Header{"Content-Type": []string{"text/event-stream"}}}, nil
		}
		admitted := false
		err = l.engine.Run(l.ctx, c, p.scope, p.input, p.id, func(e aeon.Event) error {
			if e.Kind == "start" {
				admitted = true
			}
			_, err := reply.Consume(e)
			return err
		})
		if err != nil {
			return nil, afterAdmission(err, admitted)
		}
		out, err := reply.JSON()
		if err != nil {
			return nil, afterAdmission(err, admitted)
		}
		return pluginapi.ExecutorResponse{Payload: out, Headers: http.Header{"Content-Type": []string{"application/json"}}}, nil
	case pluginabi.MethodAuthParse, pluginabi.MethodAuthLoginStart, pluginabi.MethodAuthLoginPoll, pluginabi.MethodAuthRefresh, pluginabi.MethodModelStatic, pluginabi.MethodModelForAuth, pluginabi.MethodQuotaDescribe, pluginabi.MethodQuotaFetch, pluginabi.MethodQuotaReset:
		return accounts.Handle(l.ctx, method, raw, t, l.endpoint)
	default:
		return nil, aeon.Fail(501, pluginabi.ErrorCodeNotImplemented, "unsupported plugin method")
	}
}

type plan struct {
	input              aeon.Request
	scope              aeon.Scope
	cred               aeon.Credential
	format, public, id string
}

func prepare(ctx context.Context, t aeon.Transport, r pluginapi.ExecutorRequest) (plan, error) {
	var p plan
	if r.AuthProvider != aeon.ProviderID || r.AuthID == "" {
		return p, aeon.Fail(401, "auth_failure", "missing selected Aeon credential")
	}
	if r.Alt != "" && r.Alt != "sse" {
		return p, aeon.Fail(400, "request_scoped", "unsupported Aeon route")
	}
	model := strings.TrimPrefix(r.Model, aeon.ProviderID+"/")
	if model == "" || len(model) > 200 || strings.ContainsAny(model, "/\\ \t\r\n") {
		return p, aeon.Fail(400, "request_scoped", "invalid native model name")
	}
	var err error
	src := r.SourceFormat
	if src == "" {
		src = r.Format
	}
	p.format = r.Format
	if p.format == "" {
		p.format = src
	}
	if !knownFormat(src) || !knownFormat(p.format) {
		return p, aeon.Fail(400, "request_scoped", "unsupported Aeon protocol")
	}
	payload := r.Payload
	if len(payload) == 0 {
		return p, aeon.Fail(400, "request_scoped", "CPA did not provide a final request payload")
	}
	parseFormat := src
	if src == "codex" {
		path, _ := r.Metadata["request_path"].(string)
		switch {
		case strings.HasSuffix(path, "/messages"):
			parseFormat = "claude"
		case strings.HasSuffix(path, "/chat/completions"):
			parseFormat = "openai"
		}
	}
	p.input, err = protocol.ParseWire(parseFormat, model, payload, r.OriginalRequest)
	if err != nil {
		return p, err
	}
	p.cred, err = accounts.ResolveSelected(ctx, t, r.AuthMetadata, r.AuthAttributes, r.StorageJSON)
	if err != nil {
		return p, err
	}
	// Namespaced handles are scoped to the credential record, upstream account and caller.
	// Prefer the opaque isolation scope from CPA. Fall back to a digest of the
	// incoming credential only if the invocation has no caller scope.
	session, _ := r.Metadata["canonical_session_id"].(string)
	caller, _ := r.Metadata[pluginapi.CallerScopeMetadataKey].(string)
	if caller == "" {
		auth, key := r.Headers.Get("Authorization"), r.Headers.Get("X-Api-Key")
		if auth != "" || key != "" {
			caller = auth + "\x00" + key
		} else {
			p.input.TextHistory = nil
		}
	}
	// A content-derived CPA affinity ID is useful for routing but is not a client's
	// promise that another identical transcript belongs to the same cloud thread.
	executionSession, _ := r.Metadata["execution_session_id"].(string)
	if executionSession == "" && r.Headers.Get("Session-Id") == "" && r.Headers.Get("Session_id") == "" && r.Headers.Get("X-Session-Id") == "" {
		p.input.TextHistory = nil
	}
	h := sha256.New()
	for _, v := range []string{r.AuthID, p.cred.PrincipalKey, caller} {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	p.scope = aeon.Scope{AuthID: hex.EncodeToString(h.Sum(nil)), SessionID: session, SourceAuthIndex: p.cred.SourceAuthIndex}
	p.id = "resp_" + uuid.NewString()
	p.public = aeon.ProviderID + "/" + model
	return p, nil
}
func knownFormat(s string) bool { return s == "openai-response" || s == "codex" }
func afterAdmission(err error, admitted bool) error {
	if err == nil || !admitted {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	// Once AddUserMessage (or RespondServerRequest) has succeeded, repeating it can
	// duplicate a turn or tool result. Preserve status while disabling replay.
	e := *aeon.WireError(err)
	if e.Code != pluginabi.ErrorCodeRequestScoped && e.Code != pluginabi.ErrorCodeConnectionLifecycle {
		e.Code = pluginabi.ErrorCodeStreamTruncated
	}
	return &e
}
func (m *Manager) pump(l lease, c aeon.Client, p plan, reply *protocol.Reply, streamID string, ready chan<- error) {
	defer l.release()
	// On quiesce a slow downstream may have filled the CPA stream buffer. Close it
	// to wake a blocked emit before waiting on the pump, not after the wait.
	var closeOnce sync.Once
	closeDown := func(e error) { closeOnce.Do(func() { m.bridge.closeStream(streamID, e) }) }
	cancelDone := make(chan struct{})
	stopCancel := context.AfterFunc(l.ctx, func() { defer close(cancelDone); closeDown(context.Canceled) })
	admitted := false
	var err error
	defer func() {
		if !stopCancel() {
			<-cancelDone
		}
		if recover() != nil {
			err = errors.New("Aeon stream failed")
		}
		if !admitted {
			if err == nil {
				err = errors.New("Aeon ended before admission")
			}
			ready <- err
			return
		}
		closeDown(afterAdmission(err, true))
	}()
	err = l.engine.Run(l.ctx, c, p.scope, p.input, p.id, func(e aeon.Event) error {
		if e.Kind == "start" && !admitted {
			admitted = true
			ready <- nil
		}
		if !admitted {
			return errors.New("Aeon event before admission")
		}
		frames, err := reply.Consume(e)
		if err != nil {
			return err
		}
		for _, f := range frames {
			if l.ctx.Err() != nil {
				return l.ctx.Err()
			}
			if err := m.bridge.emit(streamID, f); err != nil {
				return err
			}
		}
		return nil
	})
}
