package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestCloseUnblocksAttachRead(t *testing.T) {
	reading, canceled := make(chan struct{}), make(chan struct{})
	var cancelOnce sync.Once
	b := NewBridge(func(m string, p []byte) ([]byte, error) {
		var args map[string]any
		if err := json.Unmarshal(p, &args); err != nil {
			return nil, err
		}
		result := map[string]any{}
		switch m {
		case pluginabi.MethodHostHTTPOperationOpen:
			result["operation_id"] = "op-1"
		case pluginabi.MethodHostHTTPDoStream:
			if args["host_callback_id"] != "request-1" || args["operation_id"] != "op-1" {
				t.Errorf("missing host scope: %v", args)
			}
			result = map[string]any{"status_code": 200, "stream_id": "s"}
		case pluginabi.MethodHostHTTPStreamRead:
			close(reading)
			<-canceled
			result["done"] = true
		case pluginabi.MethodHostHTTPCancel:
			cancelOnce.Do(func() { close(canceled) })
		case pluginabi.MethodHostHTTPStreamClose:
		default:
			t.Errorf("unexpected callback: %s", m)
		}
		return json.Marshal(map[string]any{"ok": true, "result": result})
	})
	resp, err := (transport{b: b, callback: "request-1"}).Do(context.Background(), http.MethodPost, "http://127.0.0.1:1/grpc", nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = resp.Body.Read(make([]byte, 1)) }()
	<-reading
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("closing parked turn did not unblock upstream read")
	}
}
func TestEndpointIsFixedExceptExplicitLoopback(t *testing.T) {
	if _, err := parseEndpoint("loopback-test-endpoint: http://127.0.0.1:1234/grpc"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://example.org:123/grpc", "http://127.0.0.1:123/grpc?token=x", "https://localhost:123/grpc", "http://user@127.0.0.1:123/grpc"} {
		if _, err := parseEndpoint("loopback-test-endpoint: " + bad); err == nil {
			t.Errorf("accepted unsafe override %s", bad)
		}
	}
}
