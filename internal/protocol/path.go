// Package protocol defines what gateways and their clients send each other:
// frames, requests, events, errors and the paths that address gateways in a
// tree. It is the wire format shared by the web UI, the CLI and parent
// gateways, so it depends on nothing else in this module.
package protocol

import (
	"fmt"
	"strings"
)

// Path addresses a gateway relative to the gateway that receives it. The empty
// path is the receiver itself; "work/research" is the child "research" of the
// receiver's child "work". Each segment is a gateway ID (see ValidID).
type Path string

// maxIDLen is the longest gateway ID ValidID accepts.
const maxIDLen = 64

// ValidID reports whether id can name a gateway: 1 to 64 lower-case ASCII
// letters, digits and hyphens, not starting or ending with a hyphen.
func ValidID(id string) bool {
	if id == "" || len(id) > maxIDLen || id[0] == '-' || id[len(id)-1] == '-' {
		return false
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Validate returns an error unless p is empty or every segment is a valid ID.
func (p Path) Validate() error {
	if p == "" {
		return nil
	}
	if d := p.Depth(); d > MaxDepth {
		return fmt.Errorf("path %q is %d gateways deep; the most is %d", p, d, MaxDepth)
	}
	for seg := range strings.SplitSeq(string(p), "/") {
		if !ValidID(seg) {
			return fmt.Errorf("path %q: invalid segment %q", p, seg)
		}
	}
	return nil
}

// MaxDepth is how many gateways deep a path may go. It is far more than a
// tree needs; what it stops is two gateways mounted on each other, whose
// events would otherwise go round between them for ever.
const MaxDepth = 16

// Depth returns how many gateways down p leads: 0 for the empty path.
func (p Path) Depth() int {
	if p == "" {
		return 0
	}
	return strings.Count(string(p), "/") + 1
}

// Split returns the first segment of p and the path that follows it. For
// "work/research" it returns "work" and "research"; for the empty path it
// returns two empty values.
func (p Path) Split() (head string, rest Path) {
	h, r, _ := strings.Cut(string(p), "/")
	return h, Path(r)
}

// Prefix returns p as seen from the parent of the gateway with the given id:
// Path("research").Prefix("work") is "work/research", and Path("").Prefix("work")
// is "work".
func (p Path) Prefix(id string) Path {
	if p == "" {
		return Path(id)
	}
	return Path(id + "/" + string(p))
}

// Child returns the path of the child with the given id of the gateway at p:
// Path("work").Child("lab") is "work/lab", and Path("").Child("work") is
// "work".
func (p Path) Child(id string) Path {
	if p == "" {
		return Path(id)
	}
	return Path(string(p) + "/" + id)
}
