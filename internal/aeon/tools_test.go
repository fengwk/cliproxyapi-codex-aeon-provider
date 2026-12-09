package aeon

import (
	"strings"
	"testing"
)

func TestWireToolNamesAreUnambiguous(t *testing.T) {
	prefix := "clock__"
	long := strings.Repeat("x", 64)
	raw := []string{"shell", "read", prefix + "read", "curr_time", long, long[:63] + "y", strings.Repeat("z", 57)}
	var tools []Tool
	originals := map[string]bool{}
	for _, n := range raw {
		tools = append(tools, Tool{Name: n, Schema: []byte(`{"type":"object"}`)})
		originals[n] = true
	}
	bound, err := bindToolNames(prefix, tools)
	if err != nil {
		t.Fatal(err)
	}
	if bound.wire[0] != prefix+"shell" || bound.wire[6] != prefix+raw[6] {
		t.Fatal("natural alias not preserved")
	}
	for i, wire := range bound.wire {
		if !strings.HasPrefix(wire, prefix) || len(wire) > 64 || originals[wire] || wire == "clock__curr_time" || bound.client[wire] != raw[i] {
			t.Fatalf("unsafe mapping %q -> %q", raw[i], wire)
		}
	}
}
