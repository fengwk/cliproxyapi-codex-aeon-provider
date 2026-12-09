// Package provider binds the native CPA host to the Aeon protocol.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

type RawCaller func(method string, request []byte) ([]byte, error)
type Bridge struct{ call RawCaller }

func NewBridge(call RawCaller) *Bridge { return &Bridge{call: call} }

func (b *Bridge) invoke(method string, in, out any) error {
	p, err := json.Marshal(in)
	if err != nil {
		return errors.New("invalid host callback input")
	}
	raw, err := b.call(method, p)
	if err != nil {
		return errors.New("host callback failed")
	}
	var env pluginabi.Envelope
	if json.Unmarshal(raw, &env) != nil {
		return errors.New("malformed host callback envelope")
	}
	if !env.OK {
		// The host's message can contain request or credential material; do not propagate it.
		status := 502
		if env.Error != nil && env.Error.HTTPStatus >= 400 && env.Error.HTTPStatus <= 599 {
			status = env.Error.HTTPStatus
		}
		return aeon.Fail(status, "host_error", "CPA host callback failed")
	}
	if out != nil && json.Unmarshal(env.Result, out) != nil {
		return errors.New("malformed host callback result")
	}
	return nil
}

type transport struct {
	b        *Bridge
	callback string
}

type hostOperation struct {
	transport
	id   string
	stop func() bool
	done chan struct{}
	once sync.Once
}

func (t transport) operation(ctx context.Context) (*hostOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out struct {
		ID string `json:"operation_id"`
	}
	if err := t.b.invoke(pluginabi.MethodHostHTTPOperationOpen, map[string]string{"host_callback_id": t.callback}, &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		return nil, errors.New("CPA returned no operation id")
	}
	op := &hostOperation{transport: t, id: out.ID, done: make(chan struct{})}
	op.stop = context.AfterFunc(ctx, func() { defer close(op.done); op.cancel() })
	return op, nil
}
func (op *hostOperation) cancel() {
	op.once.Do(func() {
		_ = op.b.invoke(pluginabi.MethodHostHTTPCancel, map[string]string{"host_callback_id": op.callback, "operation_id": op.id}, nil)
	})
}
func (op *hostOperation) finish() {
	if !op.stop() {
		<-op.done
	}
}

func (t transport) Do(ctx context.Context, method, url string, headers http.Header, body []byte, stream bool) (*http.Response, error) {
	op, err := t.operation(ctx)
	if err != nil {
		return nil, err
	}
	req := map[string]any{"host_callback_id": t.callback, "operation_id": op.id, "method": method, "url": url, "headers": headers, "body": body}
	m := pluginabi.MethodHostHTTPDo
	if stream {
		m = pluginabi.MethodHostHTTPDoStream
	}
	var out struct {
		Status     int         `json:"status_code"`
		Headers    http.Header `json:"headers"`
		Body       []byte      `json:"body"`
		StreamID   string      `json:"stream_id"`
		StatusCode int         `json:"StatusCode"`
	}
	if err = t.b.invoke(m, req, &out); err != nil {
		op.finish()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if out.Status == 0 {
		out.Status = out.StatusCode
	}
	var r io.ReadCloser
	if !stream {
		op.finish()
		r = io.NopCloser(bytes.NewReader(out.Body))
	} else if out.StreamID == "" {
		op.cancel()
		op.finish()
		return nil, errors.New("CPA returned no HTTP stream id")
	} else {
		r = &hostBody{op: op, id: out.StreamID}
	}
	return &http.Response{StatusCode: out.Status, Header: out.Headers, Body: r}, nil
}

// Only the consumer goroutine reads. Close is concurrent-safe and releases a blocked read.
type hostBody struct {
	op       *hostOperation
	id       string
	buf      []byte
	terminal error
	once     sync.Once
}

func (r *hostBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.buf) == 0 {
		if r.terminal != nil {
			return 0, r.terminal
		}
		var c struct {
			Payload []byte `json:"payload"`
			Error   string `json:"error"`
			Done    bool   `json:"done"`
		}
		if err := r.op.b.invoke(pluginabi.MethodHostHTTPStreamRead, map[string]string{"stream_id": r.id}, &c); err != nil {
			return 0, err
		}
		if c.Error != "" {
			return 0, errors.New("CPA upstream stream interrupted")
		}
		r.buf = c.Payload
		if c.Done {
			r.terminal = io.EOF
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}
func (r *hostBody) Close() error {
	r.once.Do(func() {
		r.op.cancel()
		_ = r.op.b.invoke(pluginabi.MethodHostHTTPStreamClose, map[string]string{"stream_id": r.id}, nil)
		r.op.finish()
	})
	return nil
}

func (b *Bridge) emit(id string, payload []byte) error {
	return b.invoke(pluginabi.MethodHostStreamEmit, map[string]any{"stream_id": id, "payload": payload}, nil)
}
func (b *Bridge) closeStream(id string, err error) {
	p := map[string]any{"stream_id": id}
	if err != nil {
		e := aeon.WireError(err)
		p["error"] = e.Message
		p["error_detail"] = e
	}
	_ = b.invoke(pluginabi.MethodHostStreamClose, p, nil)
}
