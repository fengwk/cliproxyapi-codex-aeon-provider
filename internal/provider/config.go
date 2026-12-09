package provider

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"gopkg.in/yaml.v3"
)

const PluginID = "cliproxyapi-codex-aeon-provider"

// Version is set from the release tag by the Makefile.
var Version = "0.0.0-dev"

type settings struct {
	endpoint         string
	rejectTranscript bool
}

func parseSettings(raw string) (settings, error) {
	s := settings{endpoint: aeon.DefaultEndpoint}
	var values map[string]any
	if err := yaml.Unmarshal([]byte(raw), &values); err != nil {
		return s, errors.New("invalid plugin config YAML")
	}
	for k, v := range values {
		switch k {
		case "enabled", "priority", "store": // reserved by CPA
		case "history-mode":
			switch v {
			case "auto":
			case "native-only":
				s.rejectTranscript = true
			default:
				return s, errors.New("history-mode must be auto or native-only")
			}
		case "loopback-test-endpoint":
			raw, ok := v.(string)
			if !ok {
				return s, errors.New("invalid loopback-test-endpoint")
			}
			if raw != "" {
				u, err := url.Parse(raw)
				if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Path != "/grpc" || strings.Contains(raw, "#") {
					return s, errors.New("loopback-test-endpoint must be http://<loopback-ip>:<port>/grpc")
				}
				port, err := strconv.Atoi(u.Port())
				if err != nil || port < 1 || port > 65535 || !net.ParseIP(u.Hostname()).IsLoopback() {
					return s, errors.New("test endpoint requires a loopback IP literal and valid port")
				}
				s.endpoint = u.String()
			}
		default:
			return s, errors.New("unknown plugin config field")
		}
	}
	return s, nil
}
