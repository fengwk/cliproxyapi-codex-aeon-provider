package provider

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"gopkg.in/yaml.v3"
)

const PluginID = "cliproxyapi-codex-aeon-provider"
const Version = "0.1.0"

// A production credential can only ever be sent to the fixed vendor endpoint.
// The one development override is loopback-only and Client also requires a synthetic token.
func parseEndpoint(raw string) (string, error) {
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		return "", fmt.Errorf("invalid plugin config YAML")
	}
	endpoint := aeon.DefaultEndpoint
	for k, v := range cfg {
		switch k {
		case "enabled", "priority", "store": // reserved by the host
		case "loopback-test-endpoint":
			s, ok := v.(string)
			if !ok {
				return "", fmt.Errorf("loopback-test-endpoint must be a URL")
			}
			if s == "" {
				continue
			}
			u, err := url.Parse(s)
			if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Path != "/grpc" || u.Port() == "" || strings.Contains(s, "#") {
				return "", fmt.Errorf("loopback-test-endpoint must be http://<loopback-ip>:<port>/grpc")
			}
			ip := net.ParseIP(u.Hostname())
			if ip == nil || !ip.IsLoopback() {
				return "", fmt.Errorf("test endpoint must use a loopback IP literal")
			}
			endpoint = u.String()
		default:
			return "", fmt.Errorf("unknown plugin config field")
		}
	}
	return endpoint, nil
}
