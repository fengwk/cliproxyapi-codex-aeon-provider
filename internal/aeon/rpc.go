package aeon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

const maxUnary = 8 << 20

var errThreadGone = errors.New("upstream no longer recognizes the thread")

func lookup(method string) bool { return method == Thread+"Resume" || method == Thread+"Attach" }

// Some backends report an expired thread as INVALID_ARGUMENT rather than NOT_FOUND.
// Match the diagnostic on read/attach only; ordinary 400/404, permission and
// quota failures are not evidence that it is safe to create a replacement.
func missingThread(status int, raw []byte) bool {
	if status != 400 && status != 404 {
		return false
	}
	var msg struct {
		Message, Detail string
		Error           struct{ Message string }
	}
	text := string(raw)
	if json.Valid(raw) {
		if json.Unmarshal(raw, &msg) != nil {
			return false
		}
		text = msg.Message + " " + msg.Detail + " " + msg.Error.Message
	}
	text = strings.ToLower(text)
	return strings.Contains(text, "unknown thread") || strings.Contains(text, "thread not found")
}

func (c Client) post(ctx context.Context, method string, req any, stream bool) (*http.Response, error) {
	if c.Credential.AccessToken == "" || c.Transport == nil {
		return nil, Fail(401, "auth_failure", "missing selected Aeon credential")
	}
	endpoint := c.Endpoint
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if endpoint == DefaultEndpoint && strings.HasPrefix(c.Credential.AccessToken, "test-") {
		return nil, Fail(400, "request_scoped", "synthetic credentials require the loopback endpoint")
	}
	if endpoint != DefaultEndpoint && !strings.HasPrefix(c.Credential.AccessToken, "test-") {
		return nil, Fail(400, "request_scoped", "loopback mode requires a synthetic test credential")
	}
	body, err := json.Marshal(map[string]any{"method": method, "request": req})
	if err != nil {
		return nil, Fail(400, "request_scoped", "invalid Aeon payload")
	}
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	if stream {
		h.Set("Accept", "application/x-ndjson")
	}
	h.Set("Authorization", "Bearer "+c.Credential.AccessToken)
	if c.Credential.AccountID != "" {
		h.Set("ChatGPT-Account-Id", c.Credential.AccountID)
	}
	h.Set("originator", "cliproxyapi-codex-aeon-provider")
	h.Set("X-OpenAI-Product-Sku", "codex")
	h.Set("User-Agent", "cliproxyapi-codex-aeon-provider/0.1")
	resp, err := c.Transport.Do(ctx, http.MethodPost, endpoint, h, body, stream)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		if lookup(method) && (resp.StatusCode == 400 || resp.StatusCode == 404) {
			detail, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
			if readErr == nil && missingThread(resp.StatusCode, detail) {
				return nil, errThreadGone
			}
		}
		return nil, rpcFailure(resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	return resp, nil
}

func rpcFailure(status int, retry string) error {
	if status < 400 || status > 599 {
		status = 502
	}
	code := "upstream_error"
	if status == 400 || status == 413 || status == 422 {
		code = "request_scoped"
	}
	e := &pluginabi.Error{HTTPStatus: status, Code: code, Message: "Aeon upstream returned " + strconv.Itoa(status)}
	if seconds, err := strconv.ParseInt(strings.TrimSpace(retry), 10, 32); err == nil && seconds > 0 {
		e.RetryAfterSeconds = int(seconds)
	} else if until, err := http.ParseTime(retry); err == nil {
		if d := time.Until(until); d > 0 {
			e.RetryAfterSeconds = int(d.Round(time.Second) / time.Second)
		}
	}
	return e
}

// RPCError translates both string and numeric gRPC codes. Do not echo the error body.
func RPCError(raw json.RawMessage) error {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var v struct {
		Code json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return Fail(502, "upstream_error", "invalid Aeon error envelope")
	}
	code := strings.ToUpper(strings.Trim(string(v.Code), "\""))
	switch code {
	case "0", "OK":
		return nil
	case "3", "INVALID_ARGUMENT", "9", "FAILED_PRECONDITION":
		return rpcFailure(400, "")
	case "5", "NOT_FOUND":
		return rpcFailure(404, "")
	case "7", "PERMISSION_DENIED":
		return rpcFailure(403, "")
	case "8", "RESOURCE_EXHAUSTED":
		return rpcFailure(429, "")
	case "14", "UNAVAILABLE":
		return rpcFailure(503, "")
	case "16", "UNAUTHENTICATED":
		return rpcFailure(401, "")
	default:
		return rpcFailure(502, "")
	}
}

func (c Client) Unary(ctx context.Context, method string, req, out any) error {
	r, err := c.post(ctx, method, req, false)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, maxUnary+1))
	if err != nil || len(b) > maxUnary {
		return Fail(502, "upstream_error", "invalid Aeon unary response size")
	}
	var envelope struct {
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if len(bytes.TrimSpace(b)) == 0 || bytes.TrimSpace(b)[0] != '{' || json.Unmarshal(b, &envelope) != nil {
		return Fail(502, "upstream_error", "invalid Aeon JSON response")
	}
	detail := envelope.Error
	if len(envelope.Code) > 0 {
		if err := RPCError(b); err != nil {
			detail = b
		}
	}
	if err := RPCError(detail); err != nil {
		if lookup(method) && missingThread(WireError(err).HTTPStatus, detail) {
			return errThreadGone
		}
		return err
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return Fail(502, "upstream_error", "unexpected Aeon response shape")
	}
	return nil
}
func (c Client) Attach(ctx context.Context, tid string) (io.ReadCloser, error) {
	r, err := c.post(ctx, Thread+"Attach", map[string]string{"threadId": tid}, true)
	if err != nil {
		return nil, err
	}
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(ct, "application/x-ndjson") {
		r.Body.Close()
		return nil, Fail(502, "upstream_error", "Aeon Attach did not return NDJSON")
	}
	return r.Body, nil
}

// A failing response to a mutation is not necessarily a refusal: the upstream
// may have committed it before a 5xx, malformed response or disconnect. Stop
// host replay in that case, or if a previous tool result already succeeded.
func submissionError(err error, alreadySubmitted bool) error {
	e := *WireError(err)
	if e.Code != pluginabi.ErrorCodeConnectionLifecycle && (alreadySubmitted || e.HTTPStatus >= 500) {
		e.Code = pluginabi.ErrorCodeStreamTruncated
		e.Message = "Aeon submission outcome is uncertain; request will not be replayed"
	}
	return &e
}

// WireError keeps operational errors safe to publish. It drops untyped error text.
func WireError(err error) *pluginabi.Error {
	var e *pluginabi.Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &pluginabi.Error{HTTPStatus: 499, Code: "connection_lifecycle", Message: "request canceled"}
	}
	return &pluginabi.Error{HTTPStatus: 502, Code: "upstream_error", Message: "Aeon request failed"}
}
