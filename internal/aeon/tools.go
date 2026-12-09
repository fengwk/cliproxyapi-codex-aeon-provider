package aeon

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"strconv"
	"strings"
)

// Use the host-verified native credential index, never a bearer or caller ID.
// These 25 public bits are a naming convention, not an authorization key.
func toolPrefix(authIndex string) string {
	sum := sha256.Sum256([]byte(ProviderID + "/tool-alias/v1\x00" + authIndex))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:4])[:5]) + "__"
}

const maxWireToolName = 64

type toolNames struct {
	wire   []string          // same order as Prewarm.dynamicTools
	client map[string]string // exact top-level wire name -> client name
}

func bindToolNames(prefix string, tools []Tool) (toolNames, error) {
	if len(tools) == 0 {
		return toolNames{}, nil
	}
	names := toolNames{wire: make([]string, len(tools)), client: make(map[string]string, len(tools))}
	used := make(map[string]bool, len(tools)*2)
	for _, t := range tools {
		if len(t.Name) == 0 || len(t.Name) > maxWireToolName || used[t.Name] || !json.Valid(t.Schema) {
			return toolNames{}, invalid()
		}
		used[t.Name] = true
	}
	// A known built-in already has a five-character qualifier of its own.
	used["clock__curr_time"] = true
	bind := func(i int, wire string) { names.wire[i] = wire; names.client[wire] = tools[i].Name; used[wire] = true }
	// Reserve natural aliases first: a shortened alias must never displace one.
	for i, t := range tools {
		if wire := prefix + t.Name; len(wire) <= maxWireToolName && !used[wire] {
			bind(i, wire)
		}
	}
	for i, t := range tools {
		if names.wire[i] != "" {
			continue
		}
		stem := prefix + t.Name
		for n := 1; ; n++ {
			tail := "__" + strconv.Itoa(n)
			wire := stem[:min(len(stem), maxWireToolName-len(tail))] + tail
			if !used[wire] {
				bind(i, wire)
				break
			}
		}
	}
	return names, nil
}
