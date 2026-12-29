package reader

import (
	"bufio"
	"io"
	"strings"
)

// pytestStart is how the report pytest writes begins.
const pytestStart = `<?xml version="1.0" encoding="utf-8"?><testsuites`

// readPytest reads the JUnit report pytest writes to standard output
// (--junitxml=/dev/stdout) among what it prints. The report begins at the first
// pytestStart: capture keeps what tests print from coming before it, and what
// follows is the terminal's text, which repeats what a failed test printed. It
// reads as junit does, up to </testsuites>, but a testcase with no name is a
// failure: pytest writes one for pytest.exit(returncode=0) in a test, after
// which nothing runs and the exit status is 0. A report that is missing, broken
// or cut, or holds no test, or a source that fails, is a failure of no test too.
// Ran has one result a test, the worst of its parameters' ("test_a[1]"), under
// its file and classes joined by dots; a file that was skipped or failed whole is
// a result with no test. It never returns an error: a caller drops the summary of a reader that fails,
// and an exit status of 0 would then pass.
func readPytest(r io.Reader, o Options) (Summary, error) {
	in := newLimited(r, o.MaxInputBytes)
	printed := &tail{max: o.MaxFailureBytes}
	br := bufio.NewReader(io.TeeReader(in, printed))

	var s Summary
	next, err := br.Peek(len(pytestStart))
	for ; err == nil && string(next) != pytestStart; next, err = br.Peek(len(pytestStart)) {
		_, _ = br.Discard(1)
	}
	found := string(next) == pytestStart
	var parseErr error
	ranAt := map[Result]int{} // by package and test, where in s.Ran
	if found {
		parseErr = walkJUnit(br, &s, o, true, func(c *junitCase) {
			if c.name == "" {
				s.fail(Failure{Output: "[the run was ended early]"}, o)
				return
			}
			s.addCase(c, o)
			r := Result{Package: c.name}
			if c.classed {
				name, _, _ := strings.Cut(c.name, "[")
				r = Result{Package: c.pkg, Test: name}
			}
			outcome := c.outcome()
			switch i, ok := ranAt[r]; {
			case ok:
				s.Ran[i].Outcome = worse(s.Ran[i].Outcome, outcome)
			case len(s.Ran) < o.MaxRan:
				ranAt[r] = len(s.Ran)
				r.Outcome = outcome
				s.Ran = append(s.Ran, r)
			default:
				s.Truncated = true
			}
		})
	}
	// The rest, for what was printed and for the input bound.
	_, broken := io.Copy(io.Discard, br)

	whole := found && parseErr == nil
	note := ""
	switch {
	case broken != nil:
		note = "the output could not be read to its end"
	case whole && s.Passed+s.Failed+s.Skipped == 0:
		note = "no test was reported"
	case whole:
	case in.Cut:
		note = "the output is longer than what is read"
	case !found:
		note = "no report of the tests in the output"
	default:
		note = "the report of the tests could not be read"
	}
	if note != "" {
		s.fail(Failure{Output: jsNote(printed.String(), note, o.MaxFailureBytes)}, o)
	}
	s.Truncated = s.Truncated || in.Cut
	return s, nil
}

func (c *junitCase) outcome() string {
	switch {
	case c.failed:
		return OutcomeFail
	case c.skipped:
		return OutcomeSkip
	}
	return OutcomePass
}

// worse is the worse of two outcomes: a failure, then a skip.
func worse(a, b string) string {
	for _, o := range []string{OutcomeFail, OutcomeSkip} {
		if a == o || b == o {
			return o
		}
	}
	return OutcomePass
}
