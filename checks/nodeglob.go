package checks

import (
	"errors"
	"regexp"
	"strings"
)

// The globs of a runner's config and of a script, as a regular expression
// over a slash path: "**" for any number of directories, "*", "?", "[...]",
// "{a,b}" and the groups ?( ), *( ), +( ) and @( ). A negation is not read.

var errGlob = errors.New("a pattern in it is not read")

// globExpr gives the expression of a glob, without anchors.
func globExpr(glob string) (string, error) {
	if strings.HasPrefix(glob, "!") || len(glob) > maxMemberPattern {
		return "", errGlob
	}
	var b strings.Builder
	var open []string // what closes each group that is open
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		group := i+1 < len(glob) && glob[i+1] == '(' && strings.IndexByte("?*+@!", c) >= 0
		switch {
		case group:
			if c == '!' {
				return "", errGlob
			}
			b.WriteString("(?:")
			open = append(open, ")"+map[byte]string{'?': "?", '*': "*", '+': "+", '@': ""}[c])
			i++
		case c == '{':
			b.WriteString("(?:")
			open = append(open, "}")
		case c == ')' && len(open) > 0 && open[len(open)-1][0] == ')':
			b.WriteString(open[len(open)-1])
			open = open[:len(open)-1]
		case c == '}' && len(open) > 0 && open[len(open)-1] == "}":
			b.WriteByte(')')
			open = open[:len(open)-1]
		case c == ',' && len(open) > 0 && open[len(open)-1] == "}", c == '|' && len(open) > 0:
			b.WriteByte('|')
		case c == '*':
			switch {
			case !strings.HasPrefix(glob[i:], "**"):
				b.WriteString("[^/]*")
			case strings.HasPrefix(glob[i:], "**/"):
				b.WriteString("(?:[^/]*/)*")
				i += 2
			default:
				b.WriteString(".*")
				i++
			}
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			end := strings.IndexByte(glob[i+1:], ']')
			if end < 1 {
				return "", errGlob
			}
			class := glob[i+1 : i+1+end]
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i += end + 1
		case c == '\\':
			return "", errGlob
		default:
			b.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		}
	}
	if len(open) > 0 {
		return "", errGlob
	}
	return b.String(), nil
}

// globs compiles each pattern, between what stands before and after it.
func globs(before string, patterns []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range patterns {
		expr, err := globExpr(strings.TrimPrefix(p, "./"))
		if err != nil {
			return nil, err
		}
		re, err := regexp.Compile("^" + before + expr + "$")
		if err != nil {
			return nil, errGlob
		}
		out = append(out, re)
	}
	return out, nil
}

func matchesAny(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}
