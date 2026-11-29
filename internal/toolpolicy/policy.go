// Package toolpolicy defines the immutable tool boundary admitted with a turn.
package toolpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Policy restricts exact Nanite tool names. Floor augments the runtime safety floor.
type Policy struct {
	ID         string   `json:"id"`
	Revision   string   `json:"revision"`
	Restricted bool     `json:"restricted"`
	Allow      []string `json:"allow"`
	Floor      []string `json:"floor"`
}

// ErrUnreadable refuses recovery when a stored policy cannot be trusted.
var ErrUnreadable = errors.New("nanite: stored tool policy is unreadable; discard the interrupted turn")

// Validate bounds untrusted input and rejects patterns; names are exact.
func (p Policy) Validate() error {
	if len(p.ID) > 1024 || len(p.Revision) > 1024 || len(p.Allow)+len(p.Floor) > 4096 {
		return errors.New("tool policy exceeds size limits")
	}
	for _, names := range [][]string{p.Allow, p.Floor} {
		for _, n := range names {
			if strings.TrimSpace(n) == "" || len(n) > 256 || strings.ContainsAny(n, "*?[]\x00\r\n") {
				return fmt.Errorf("invalid exact tool name %q", n)
			}
		}
	}
	raw, _ := json.Marshal(p)
	if len(raw) > 64<<10 {
		return errors.New("tool policy exceeds 64 KiB")
	}
	return nil
}

// Allows preserves the safety floor even for a restricted empty intersection.
func (p Policy) Allows(name string) bool {
	return !p.Restricted || name == "ask_user" || name == "return_result" || name == "tool_describe" || slices.Contains(p.Floor, name) || slices.Contains(p.Allow, name)
}

// Copy returns a canonical value with detached slices.
func (p Policy) Copy() Policy {
	p.Allow = slices.Clone(p.Allow)
	p.Floor = slices.Clone(p.Floor)
	slices.Sort(p.Allow)
	p.Allow = slices.Compact(p.Allow)
	slices.Sort(p.Floor)
	p.Floor = slices.Compact(p.Floor)
	return p
}

// Intersect cannot grant a child capabilities absent from its parent. A child's
// requested floor cannot turn a forbidden name into an allowed one.
func Intersect(parent, child Policy) Policy {
	if !child.Restricted {
		return parent.Copy()
	}
	if !parent.Restricted {
		out := child.Copy()
		out.Floor = append(out.Floor, parent.Floor...)
		return out.Copy()
	}
	out := child.Copy()
	out.Allow = nil
	out.Floor = slices.Clone(parent.Floor)
	for _, n := range append(slices.Clone(child.Allow), child.Floor...) {
		if parent.Allows(n) {
			out.Allow = append(out.Allow, n)
		}
	}
	return out.Copy()
}

type envelope struct {
	Version int     `json:"version"`
	Policy  *Policy `json:"policy"`
	Digest  string  `json:"digest"`
}

// Encode is the versioned, digest-checked durable representation.
func Encode(p Policy) json.RawMessage {
	p = p.Copy()
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	out, _ := json.Marshal(envelope{1, &p, hex.EncodeToString(sum[:])})
	return out
}

// Decode distinguishes genuine legacy rows from missing new-format snapshots.
func Decode(raw []byte, version int) (Policy, error) {
	if version == 0 && len(raw) == 0 {
		return Policy{}, nil
	}
	if version != 1 {
		return Policy{}, ErrUnreadable
	}
	var e envelope
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&e); err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	var extra any
	if d.Decode(&extra) != io.EOF || e.Version != 1 || e.Policy == nil {
		return Policy{}, ErrUnreadable
	}
	if err := e.Policy.Validate(); err != nil {
		return Policy{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	p := e.Policy.Copy()
	canonical, _ := json.Marshal(p)
	sum := sha256.Sum256(canonical)
	if e.Digest != hex.EncodeToString(sum[:]) {
		return Policy{}, ErrUnreadable
	}
	return p, nil
}
