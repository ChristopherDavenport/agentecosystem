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
	err := walkJUnit(in, &s, o, false, func(c *junitCase) { s.addCase(c, o) })
	if in.Cut {
		s.Truncated = true
	}
	return s, err
}

// A junitCase is one testcase element of a report.
type junitCase struct {
	pkg, name       string // pkg is the suite's name where classed is false
	classed         bool
	failed, skipped bool
	out             *tail
}

// addCase counts how a testcase ended.
func (s *Summary) addCase(c *junitCase, o Options) {
	switch {
	case c.failed:
		s.fail(Failure{Package: c.pkg, Test: c.name, Output: strings.TrimSpace(c.out.String())}, o)
	case c.skipped:
		s.Skipped++
	default:
		s.Passed++
	}
}

// fail counts a failure and keeps it while there is room.
func (s *Summary) fail(f Failure, o Options) {
	s.Failed++
	if len(s.Failures) < o.MaxFailures {
		s.Failures = append(s.Failures, f)
	} else {
		s.Truncated = true
	}
}

// walkJUnit reads the elements of a report from r and hands each testcase to
// end. With first set it stops where the first root element does. What it could
// not read is counted in s.
func walkJUnit(r io.Reader, s *Summary, o Options, first bool, end func(*junitCase)) error {
	d := xml.NewDecoder(r)
	d.Strict = true
	d.Entity = nil
	d.CharsetReader = nil

	var suites []string
	var cur *junitCase
	var failDepth int // depth of the open failure/error element, 0 when none
	depth := 0
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			s.Unparsed++
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxXMLDepth {
				s.Unparsed++
				s.Truncated = true
				return errors.New("reader: the XML is nested deeper than the bound")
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
				classed := pkg != ""
				if pkg == "" && len(suites) > 0 {
					pkg = suites[len(suites)-1]
				}
				cur = &junitCase{pkg: pkg, classed: classed, name: attr("name"), out: &tail{max: o.MaxFailureBytes}}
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
					end(cur)
					cur = nil
				}
			}
			depth--
			if first && depth == 0 {
				return nil
			}
		}
	}
}
