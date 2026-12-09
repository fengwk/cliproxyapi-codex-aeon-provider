// Package aeon contains the Codex Cloud thread protocol; it has no CPA host state.
package aeon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

const ProviderID = "codex-aeon"
const DefaultEndpoint = "https://codex-cloud-backend.chatgpt.com/grpc"
const Thread = "/oaiproto.codex_app_server_backend.ThreadService/"
const Discovery = "/oaiproto.codex_app_server_backend.DiscoveryService/"

type Credential struct{ AccessToken, AccountID, PrincipalKey, SourceAuthIndex string }
type Scope struct{ AuthID, SessionID, SourceAuthIndex string }
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}
type ToolResult struct {
	ID, Text string
	Failed   bool
}
type Request struct {
	Model, Instructions, DeveloperInstructions, Effort, ServiceTier, PreviousID string
	Summary                                                                     bool // request the public auto summary, never internal reasoning
	// Input uses the AddUserMessage input.values shape; history before a trailing tool result
	// is not re-submitted when resuming a parked cloud turn.
	Input   []map[string]any
	Tools   []Tool
	Results []ToolResult
	// TextHistory describes a full, plain-text client transcript, not a provider handle.
	TextHistory      *TextHistory `json:"-"`
	HasRoleHistory   bool         `json:"-"`
	RejectTranscript bool         `json:"-"`
}
type Usage struct{ Input, Cached, Output, Reasoning int64 }
type Call struct{ ID, Name, Arguments string }

// Kind is one of: start (admitted), text, summary, tool, usage, done (also when parked).
type Event struct {
	Kind, Text string
	Call       Call
	Usage      Usage
}

// Transport uses the selected host context. Close must unblock a concurrent streaming Read.
type Transport interface {
	Do(ctx context.Context, method, url string, headers http.Header, body []byte, stream bool) (*http.Response, error)
}
type RPC interface {
	Unary(ctx context.Context, method string, request, result any) error
	Attach(ctx context.Context, threadID string) (io.ReadCloser, error)
}
type Client struct {
	Transport  Transport
	Endpoint   string
	Credential Credential
}

// Fail constructs a sanitized wire error. Never pass untrusted upstream text or credentials.
func Fail(status int, code, message string) error {
	return &pluginabi.Error{HTTPStatus: status, Code: code, Message: message}
}
