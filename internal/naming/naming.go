// Package naming holds the naming and pattern-moving rules the derived
// checks (package checks) and a project's own checks (package project)
// share, so a module below the root is named and scoped the same way
// whichever of them found it.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
)

// Slug makes a directory path a name part: lower case letters and digits,
// every other run of characters one dash, no dash at either end.
func Slug(dir string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(dir) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// ShortHash is the first n hex digits of the SHA-256 of s.
func ShortHash(s string, n int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:n]
}

// Fit joins base and a suffix with "-", cutting base so the result is at
// most max bytes.
func Fit(base, suffix string, max int) string {
	room := max - len(suffix) - 1
	if len(base) > room {
		base = strings.TrimRight(base[:room], "-_")
	}
	return base + "-" + suffix
}

// MovePattern puts a restore pattern under dir when the grammar of
// agentworkspace.ParseRestore can say it: a literal path or dir/**.
// A pattern that matches at any depth (**/name, **/glob, **/dir/**) would
// need a wildcard in the middle of a path, which the grammar refuses, so
// it is kept as it is and wide is true.
func MovePattern(pat, dir string) (moved string, wide bool) {
	rp, err := agentworkspace.ParseRestore(pat)
	if err != nil {
		return pat, true
	}
	if _, anchored := rp.Anchor(); !anchored {
		return pat, true
	}
	cand := dir + "/" + pat
	if _, err := agentworkspace.ParseRestore(cand); err != nil {
		return pat, true // a directory name the grammar cannot take
	}
	return cand, false
}

// SafeKey returns s when it is a plausible key or check name
// (^[A-Za-z0-9_-]{1,40}$), otherwise "<key>". Text taken from a project's file
// goes into a message only through it.
func SafeKey(s string) string {
	if s == "" || len(s) > 40 {
		return "<key>"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "<key>"
		}
	}
	return s
}

// SafePath returns a slash path with every component that does not match
// ^[A-Za-z0-9._-]{1,64}$ replaced by "<dir>".
func SafePath(p string) string {
	parts := strings.Split(p, "/")
	for i, c := range parts {
		ok := c != "" && len(c) <= 64
		for j := 0; ok && j < len(c); j++ {
			b := c[j]
			ok = b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '.' || b == '_' || b == '-'
		}
		if !ok {
			parts[i] = "<dir>"
		}
	}
	return strings.Join(parts, "/")
}
