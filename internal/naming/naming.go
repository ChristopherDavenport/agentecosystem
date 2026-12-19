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
