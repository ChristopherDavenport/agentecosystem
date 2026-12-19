package reader

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

const maxXMLDepth = 32

// readJUnit reads a JUnit XML report: testsuites, testsuite and testcase
// elements, with failure, error and skipped children. The decoder fetches
// nothing (Go's encoding/xml resolves no external entity, and no charset
// reader is set), is bounded in depth and in input, and keeps only the
// attributes and the failure text it needs. A testcase with an error or a
// failure child fails; with a skipped child it is skipped. The failure's
// message attribute and its text are its output.
func readJUnit(r io.Reader, o Options) (Summary, error) {
	var s Summary
	in := newLimited(r, o.MaxInputBytes)
	d := xml.NewDecoder(in)
	d.Strict = true
	d.Entity = nil
	d.CharsetReader = nil

	var suites []string
	type caseState struct {
		pkg, name string
		failed    bool
		skipped   bool
		out       *tail
	}
	var cur *caseState
	var failDepth int // depth of the open failure/error element, 0 when none
	depth := 0
	var readErr error
	for {
		tok, err := d.Token()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
				s.Unparsed++
			}
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxXMLDepth {
				s.Unparsed++
				s.Truncated = true
				readErr = errors.New("reader: the XML is nested deeper than the bound")
				goto done
			}
			attr := func(n string) string {
				for _, a := range t.Attr {
					if a.Name.Local == n {
						return clean(a.Value)
					}
				}
				return ""
			}
			switch t.Name.Local {
			case "testsuite":
				suites = append(suites, attr("name"))
			case "testcase":
				pkg := attr("classname")
				if pkg == "" && len(suites) > 0 {
					pkg = suites[len(suites)-1]
				}
				cur = &caseState{pkg: pkg, name: attr("name"), out: &tail{max: o.MaxFailureBytes}}
			case "failure", "error":
				if cur != nil {
					cur.failed = true
					if m := attr("message"); m != "" {
						cur.out.write(m + "\n")
					}
					failDepth = depth
				}
			case "skipped":
				if cur != nil {
					cur.skipped = true
				}
			}
		case xml.CharData:
			if cur != nil && failDepth > 0 {
				cur.out.write(string(t))
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "testsuite":
				if len(suites) > 0 {
					suites = suites[:len(suites)-1]
				}
			case "failure", "error":
				if depth == failDepth {
					failDepth = 0
				}
			case "testcase":
				if cur != nil {
					switch {
					case cur.failed:
						s.Failed++
						if len(s.Failures) < o.MaxFailures {
							s.Failures = append(s.Failures, Failure{Package: cur.pkg, Test: cur.name, Output: strings.TrimSpace(cur.out.String())})
						} else {
							s.Truncated = true
						}
					case cur.skipped:
						s.Skipped++
					default:
						s.Passed++
					}
					cur = nil
				}
			}
			depth--
		}
	}
done:
	if in.Cut {
		s.Truncated = true
	}
	return s, readErr
}
