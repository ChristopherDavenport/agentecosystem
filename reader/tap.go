package reader

import (
	"io"
	"regexp"
	"strings"
)

var tapResult = regexp.MustCompile(`^(not ok|ok)\b\s*(\d+)?\s*(?:-\s*)?(.*)$`)

// readTAP reads TAP version 13 or 14 output: ok and not ok lines, the
// SKIP and TODO directives, a plan line, and Bail out!. An "ok # SKIP" or
// "not ok # TODO" counts as skipped. The comment lines and the YAML block
// that follow a "not ok" are kept, raw, as its output; the block is not
// parsed. Indented test lines of a subtest are not counted: the parent
// line that summarises them is.
func readTAP(r io.Reader, o Options) (Summary, error) {
	var s Summary
	in := newLimited(r, o.MaxInputBytes)
	ls := newLines(in, o.MaxLineBytes)
	var cur *tail // output of the failure being read
	var curName string
	inYAML := false
	flush := func() {
		if cur == nil {
			return
		}
		s.Failed++
		if len(s.Failures) < o.MaxFailures {
			s.Failures = append(s.Failures, Failure{Test: curName, Output: cur.String()})
		} else {
			s.Truncated = true
		}
		cur = nil
	}
	var readErr error
	for {
		line, cut, err := ls.next()
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
		text := clean(string(line))
		if cut {
			s.Unparsed++
			continue
		}
		if inYAML {
			if strings.TrimSpace(text) == "..." {
				inYAML = false
			} else if cur != nil {
				cur.write(text + "\n")
			}
			continue
		}
		trim := strings.TrimSpace(text)
		switch {
		case trim == "":
		case strings.HasPrefix(text, " ") || strings.HasPrefix(text, "\t"):
			if trim == "---" && cur != nil {
				inYAML = true
			} else if strings.HasPrefix(trim, "#") && cur != nil {
				cur.write(trim + "\n")
			} else if trim == "---" {
				inYAML = true
			} else if !strings.HasPrefix(trim, "ok") && !strings.HasPrefix(trim, "not ok") && !strings.HasPrefix(trim, "1..") && !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "TAP") {
				s.Unparsed++
			}
		case strings.HasPrefix(text, "TAP version"), regexp.MustCompile(`^1\.\.\d+`).MatchString(text):
		case strings.HasPrefix(text, "#"):
			if cur != nil {
				cur.write(text + "\n")
			}
		case strings.HasPrefix(strings.ToLower(text), "bail out!"):
			flush()
			cur, curName = &tail{max: o.MaxFailureBytes}, ""
			cur.write(text + "\n")
			flush()
		default:
			m := tapResult.FindStringSubmatch(text)
			if m == nil {
				s.Unparsed++
				continue
			}
			flush()
			desc, directive := m[3], ""
			if i := strings.Index(desc, " #"); i >= 0 {
				directive = strings.ToUpper(strings.TrimSpace(desc[i+2:]))
				desc = strings.TrimSpace(desc[:i])
			} else if strings.HasPrefix(desc, "#") {
				directive = strings.ToUpper(strings.TrimSpace(desc[1:]))
				desc = ""
			}
			skipped := strings.HasPrefix(directive, "SKIP") || (m[1] == "not ok" && strings.HasPrefix(directive, "TODO"))
			switch {
			case skipped:
				s.Skipped++
			case m[1] == "ok":
				s.Passed++
			default:
				cur, curName = &tail{max: o.MaxFailureBytes}, desc
				if curName == "" && m[2] != "" {
					curName = "test " + m[2]
				}
			}
		}
	}
	flush()
	if in.Cut {
		s.Truncated = true
	}
	return s, readErr
}
