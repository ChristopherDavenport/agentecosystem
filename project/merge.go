package project

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentecosystem/internal/naming"
)

// moveUnder is naming.MovePattern, the rule checks.Discover applies to a
// module below the root.
func moveUnder(pat, dir string) (string, bool) { return naming.MovePattern(pat, dir) }

const maxName = 40

// Named is a project check with the name a harness offers it under.
type Named struct {
	Name  string
	File  File
	Check Check
	// Dir is the file's directory within the tree; "" is the root.
	Dir string
}

// FileDir is the directory of a file, "" for the root.
func FileDir(f File) string {
	d := path.Dir(f.Path)
	if d == "." {
		return ""
	}
	return d
}

// Merge names the checks of the files and puts them beside the checks an
// ecosystem ships and the person's configuration.
//
// A check of the root file keeps its name; a check of a file below the root
// is <name>-<slug of its directory>, the slug rule checks.Discover uses. A
// name an ecosystem ships (derived) is refused with a note: only the person's
// configuration replaces a shipped check. A name the configuration has is
// dropped with a note that the configuration's check is in force. Two
// checks that collide after naming: the later, by depth and file path, gets a short
// hash of its file's path as a suffix, with a note. The result is ordered
// by depth, file path, then check name.
func Merge(files []File, derived, configured []string) (out []Named, notes []string) {
	files = slices.Clone(files)
	// The root file first, then by depth: a root file's names are settled
	// before a nested file's, so a collision never renames the root's check.
	slices.SortFunc(files, func(a, b File) int {
		if c := strings.Count(a.Path, "/") - strings.Count(b.Path, "/"); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	used := map[string]bool{}
	for _, f := range files {
		cs := slices.Clone(f.Checks)
		slices.SortFunc(cs, func(a, b Check) int { return strings.Compare(a.Name, b.Name) })
		dir := FileDir(f)
		for _, c := range cs {
			name := c.Name
			if dir != "" {
				s := naming.Slug(dir)
				if s == "" {
					s = "dir"
				}
				if len(c.Name)+1+len(s) <= maxName {
					name = c.Name + "-" + s
				} else {
					name = naming.Fit(c.Name+"-"+s, naming.ShortHash(f.Path, 6), maxName)
				}
			}
			switch {
			case slices.Contains(derived, name):
				notes = append(notes, fmt.Sprintf("%s: checks.%s: an ecosystem ships a check of this name; name it differently (only your own configuration replaces a shipped check)", naming.SafePath(f.Path), naming.SafeKey(c.Name)))
				continue
			case slices.Contains(configured, name):
				notes = append(notes, fmt.Sprintf("%s: checks.%s: dropped: the configuration's check of this name is in force", naming.SafePath(f.Path), naming.SafeKey(c.Name)))
				continue
			}
			if used[name] {
				base := name
				name = naming.Fit(base, naming.ShortHash(f.Path, 6), maxName)
				for n := 0; used[name] || slices.Contains(derived, name) || slices.Contains(configured, name); n++ {
					name = naming.Fit(base, naming.ShortHash(f.Path+"/"+fmt.Sprint(n), 8), maxName)
				}
				notes = append(notes, fmt.Sprintf("%s: checks.%s: another check had the name; this one is offered as %s", naming.SafePath(f.Path), naming.SafeKey(c.Name), name))
			}
			used[name] = true
			out = append(out, Named{Name: name, File: f, Check: c, Dir: dir})
		}
	}
	return out, notes
}
