//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const pluginID = "cliproxyapi-codex-aeon-provider"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func artifact(t *testing.T, env string) string {
	t.Helper()
	p := os.Getenv(env)
	if !filepath.IsAbs(p) {
		t.Fatalf("%s must be an absolute path to a local artifact", env)
	}
	s, e := os.Stat(p)
	check(t, e)
	if !s.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file", env)
	}
	return p
}

type host struct {
	url, auth string
	client    *http.Client
	done      chan struct{}
	restart   func(*testing.T) host
}

// Listening on the public HTTP port precedes installation of the file watcher.
// Wait for watcher readiness before testing a *hot* credential import.
type startupLog struct {
	mu    sync.Mutex
	data  bytes.Buffer
	ready chan struct{}
	once  sync.Once
}

func (l *startupLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.data.Write(p)
	if bytes.Contains(p, []byte("file watcher started for config and auth directory changes")) {
		l.once.Do(func() { close(l.ready) })
	}
	return n, err
}

func (l *startupLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.String()
}

func start(t *testing.T, endpoint string) host {
	t.Helper()
	cpa, plugin := artifact(t, "CPA_BINARY"), artifact(t, "AEON_PLUGIN")
	dir := t.TempDir()
	auth := filepath.Join(dir, "auth")
	plugins := filepath.Join(dir, "plugins")
	arch := filepath.Join(plugins, runtime.GOOS, runtime.GOARCH)
	check(t, os.MkdirAll(arch, 0700))
	check(t, os.Mkdir(auth, 0700))
	// Native CPA owns this synthetic Codex credential; never read the operator's auth-dir.
	native := fmt.Sprintf(`{
		"type":"codex","account_id":"smoke-account","email":"smoke@example.invalid",
		"access_token":"test-synthetic","refresh_token":"test-refresh","id_token":"",
		"expired":"2099-01-01T00:00:00-07:00","last_refresh":%q,
		"plan_type":"plus","priority":9,"disabled":false
	}`, time.Now().UTC().Format(time.RFC3339))
	check(t, os.WriteFile(filepath.Join(auth, "codex-source.json"), []byte(native), 0600))
	lib, e := os.ReadFile(plugin)
	check(t, e)
	ext := map[string]string{"darwin": ".dylib", "windows": ".dll"}[runtime.GOOS]
	if ext == "" {
		ext = ".so"
	}
	check(t, os.WriteFile(filepath.Join(arch, pluginID+ext), lib, 0700))
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	check(t, e)
	addr := listener.Addr().(*net.TCPAddr)
	config := fmt.Sprintf(`config-version: 8
server:
  host: 127.0.0.1
  port: %d
management:
  secret-key: "test-manager"
  disable-control-panel: true
  disable-auto-update-panel: true
access:
  api-keys: [test-client]
observability:
  logs:
    debug: true
oauth:
  auth-dir: %q
plugins:
  enabled: true
  dir: %q
  configs:
    %s:
      enabled: true
      loopback-test-endpoint: %q
`, addr.Port, auth, plugins, pluginID, endpoint)
	cfg := filepath.Join(dir, "config.yaml")
	check(t, os.WriteFile(cfg, []byte(config), 0600))
	check(t, listener.Close())
	return launch(t, cpa, dir, auth, cfg, "http://"+addr.String())
}

func launch(t *testing.T, cpa, dir, auth, cfg, baseURL string) host {
	t.Helper()
	cmd := exec.Command(cpa, "--local-model", "--config", cfg)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "USERPROFILE=" + dir, "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost"}
	log := startupLog{ready: make(chan struct{})}
	cmd.Stdout = &log
	cmd.Stderr = &log
	check(t, cmd.Start())
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	tr := &http.Transport{}
	stop := sync.OnceFunc(func() { tr.CloseIdleConnections(); _ = cmd.Process.Kill(); <-done })
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			var diagnostics []string
			for _, line := range strings.Split(log.String(), "\n") {
				if !strings.Contains(line, "gin_logger.go") {
					diagnostics = append(diagnostics, line)
				}
			}
			s := strings.Join(diagnostics, "\n")
			if len(s) > 9000 {
				s = s[:4000] + "\n...\n" + s[len(s)-5000:]
			}
			t.Logf("isolated CPA: %s", strings.NewReplacer("test-synthetic", "[redacted]", "test-client", "[redacted]").Replace(s))
		}
	})
	select {
	case <-log.ready:
	case <-done:
		t.Fatal("CPA stopped before the credential watcher was ready")
	case <-time.After(15 * time.Second):
		t.Fatal("CPA did not start its credential watcher")
	}
	return host{url: baseURL, auth: auth, client: &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, done: done,
		restart: func(t *testing.T) host { stop(); return launch(t, cpa, dir, auth, cfg, baseURL) },
	}
}

func (h host) request(path, session, body string) (int, string, string, error) {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	req, e := http.NewRequest(method, h.url+path, strings.NewReader(body))
	if e != nil {
		return 0, "", "", e
	}
	if strings.HasPrefix(path, "/v8/management/") || strings.HasPrefix(path, "/v0/management/") {
		req.Header.Set("Authorization", "Bearer test-manager")
	} else {
		req.Header.Set("Authorization", "Bearer test-client")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session_id", session)
	if path == "/v1/messages" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	res, e := h.client.Do(req)
	if e != nil {
		return 0, "", "", e
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, res.Header.Get("Content-Type"), string(b), e
}

func (h host) models(t *testing.T, want bool) {
	t.Helper()
	var status int
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		select {
		case <-h.done:
			t.Fatal("CPA exited during model discovery")
		default:
		}
		var body string
		var err error
		status, _, body, err = h.request("/v1/models", "", "")
		if err != nil || status != 200 {
			continue
		}
		var list struct{ Data []struct{ ID string } }
		check(t, json.Unmarshal([]byte(body), &list))
		found := false
		for _, m := range list.Data {
			if strings.HasPrefix(m.ID, "codex-aeon/") {
				if !want || m.ID != model {
					t.Fatalf("unexpected Aeon model %q before/after discovery (want=%t)", m.ID, want)
				}
				found = true
			}
		}
		if found == want {
			return
		}
	}
	t.Fatalf("timed out waiting for discovered model (want=%t, last HTTP %d)", want, status)
}
