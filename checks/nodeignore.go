package checks

import (
	"path"
	"regexp"
	"strings"
)

// Whether git ignores a file, as far as the tree's own ignore files say: the
// person's and the system's are not in it, and what is tracked though ignored
// is taken as ignored.

const maxIgnoreRules = 1000 // of one file

type ignoreRule struct {
	match           *regexp.Regexp // against a path below the file's directory
	negated, onlyIn bool           // onlyIn: it names directories alone
}

// parseIgnore reads the lines of a .gitignore. A pattern that is not read is
// passed over, which can only leave a file not ignored.
func parseIgnore(src string) []ignoreRule {
	var out []ignoreRule
	for line := range strings.Lines(src) {
		line = strings.TrimRight(line, " \t\r\n")
		if line == "" || strings.HasPrefix(line, "#") || len(out) >= maxIgnoreRules {
			continue
		}
		var r ignoreRule
		line, r.negated = strings.CutPrefix(line, "!")
		line, r.onlyIn = strings.CutSuffix(line, "/")
		// A "/" before the end ties the pattern to the file's directory.
		before := "(?:.*/)?"
		if strings.Contains(line, "/") {
			line, before = strings.TrimPrefix(line, "/"), ""
		}
		expr, err := globExpr(line)
		if err != nil {
			continue
		}
		re, err := regexp.Compile("^" + before + expr + "$")
		if err != nil {
			continue
		}
		r.match = re
		out = append(out, r)
	}
	return out
}

// ignoreFile reads the rules of a file, once.
func (t *nodeTree) ignoreFile(name string) []ignoreRule {
	if rules, ok := t.ignores[name]; ok {
		return rules
	}
	var rules []ignoreRule
	if t.isPath(name) {
		if src, err := readBounded(t.fsys, name); err == nil {
			rules = parseIgnore(string(src))
		}
	}
	t.ignores[name] = rules
	return rules
}

// ignored says whether git ignores a path of the repository at top: it, or a
// directory it is in, is what the last matching rule of the ignore files above
// it names.
func (t *nodeTree) ignored(top, name string) bool {
	rel, ok := relative(top, name)
	if !ok {
		return false
	}
	segs := strings.Split(rel, "/")
	for n := 1; n <= len(segs); n++ {
		at := path.Join(top, path.Join(segs[:n]...))
		directory := n < len(segs) || t.isDir(at)
		ignored := false
		apply := func(base string, rules []ignoreRule) {
			below, ok := relative(base, at)
			for _, r := range rules {
				if ok && (directory || !r.onlyIn) && r.match.MatchString(below) {
					ignored = !r.negated
				}
			}
		}
		apply(top, t.ignoreFile(path.Join(top, ".git/info/exclude")))
		for i := range n {
			base := path.Join(top, path.Join(segs[:i]...))
			apply(base, t.ignoreFile(path.Join(base, ".gitignore")))
		}
		if ignored {
			return true
		}
	}
	return false
}
