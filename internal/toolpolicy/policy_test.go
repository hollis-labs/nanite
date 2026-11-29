package toolpolicy

import (
	"errors"
	"testing"
)

func TestBoundaryAndInheritance(t *testing.T) {
	parent := Policy{ID: "parent", Restricted: true, Allow: []string{"read"}, Floor: []string{"card_ask"}}
	child := Intersect(parent, Policy{ID: "child", Restricted: true, Allow: []string{"write"}, Floor: []string{"write"}})
	for _, n := range []string{"read", "write", "unknown"} {
		if child.Allows(n) {
			t.Fatalf("child widened to %s", n)
		}
	}
	for _, n := range []string{"card_ask", "ask_user", "return_result", "tool_describe"} {
		if !child.Allows(n) {
			t.Fatalf("lost safety floor %s", n)
		}
	}
	if got := Intersect(parent, Policy{}); got.Allows("write") || !got.Allows("read") {
		t.Fatal("unrestricted child widened parent")
	}
}
func TestSnapshotRoundTripAndCorruption(t *testing.T) {
	p := Policy{ID: "snapshot", Revision: "19", Restricted: true, Allow: []string{"b", "a"}}
	raw := Encode(p)
	p.Allow[0] = "mutated"
	got, err := Decode(raw, 1)
	if err != nil || !got.Allows("b") || got.Allows("mutated") {
		t.Fatalf("snapshot %+v %v", got, err)
	}
	for _, tc := range []struct {
		raw     []byte
		version int
	}{{nil, 1}, {raw, 2}, {[]byte(`null`), 1}, {[]byte(`{"version":1,"policy":{},"digest":"wrong"}`), 1}, {append(raw, 'x'), 1}} {
		if _, err := Decode(tc.raw, tc.version); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("accepted corrupt snapshot: %s %v", tc.raw, err)
		}
	}
	if got, err := Decode(nil, 0); err != nil || !got.Allows("legacy") {
		t.Fatal("legacy row lost compatibility")
	}
}
func TestValidateExactNames(t *testing.T) {
	for _, name := range []string{"", " ", "mcp*", "x?", "[x]", "x\ny"} {
		if (Policy{Allow: []string{name}}).Validate() == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}
