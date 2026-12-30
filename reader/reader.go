// Package reader reads the output of a test run into a summary: how
// many passed, failed and were skipped, and which failed with what they
// printed.
//
// The output is written by project code, which the model that edits the
// project controls. A reader therefore trusts it for nothing but the
// summary, and costs bounded memory and time whatever it is given: the
// input, each line, the failures kept and the text kept for each are all
// bounded. Every string in a [Failure] is the project's own raw text, and
// is untrusted: a caller must clean it before showing it as its own words
// (a name or an output line can claim anything). Invalid UTF-8 is
// replaced, and nothing else is changed.
package reader

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Options bounds a read. A zero value takes the default.
type Options struct {
	// MaxFailures is how many failures are kept in Summary.Failures; the
	// rest are counted in Failed. Default 50.
	MaxFailures int
	// MaxFailureBytes is how much output is kept for one failure, its
	// last bytes. Default 2048.
	MaxFailureBytes int
	// MaxLineBytes is the longest line read whole; a longer one is cut
	// and counted as unparsed. A report of vitest or jest is one line that
	// js-test reads as a stream, whatever its length. Default 1 MiB.
	MaxLineBytes int
	// MaxRan is how many top-level test results Summary.Ran keeps.
	// Default 5000.
	MaxRan int
	// MaxInputBytes is how much of the input is read; the rest is left
	// and Truncated is set. Default 64 MiB.
	MaxInputBytes int64
	// Root is the directory of the project as the run saw it: a path of a
	// report under it is named relative to it, with forward slashes, and
	// others stay as they are. It must be the real path, with symbolic
	// links resolved, since the runners report real paths. Only the
	// js-test reader uses it.
	Root string
}

func (o Options) withDefaults() Options {
	if o.MaxFailures <= 0 {
		o.MaxFailures = 50
	}
	if o.MaxFailureBytes <= 0 {
		o.MaxFailureBytes = 2048
	}
	if o.MaxLineBytes <= 0 {
		o.MaxLineBytes = 1 << 20
	}
	if o.MaxRan <= 0 {
		o.MaxRan = 5000
	}
	if o.MaxInputBytes <= 0 {
		o.MaxInputBytes = 64 << 20
	}
	return o
}

// A Failure is one failed test, or a failure of a package (a build
// error, a timeout, a panic outside any test), whose Test is then empty.
// Every field is untrusted text.
type Failure struct {
	Package string `json:"package,omitempty"`
	Test    string `json:"test,omitempty"`
	// Output is the last part of what the test printed; from js-test, the
	// first part of a test's error.
	Output string `json:"output,omitempty"`
}

// The outcomes a Result has.
const (
	OutcomePass = "pass"
	OutcomeFail = "fail"
	OutcomeSkip = "skip"
)

// A Result is how one test ended: a top-level one, except for js-test.
// Both fields are untrusted text.
type Result struct {
	Package string `json:"package"`
	Test    string `json:"test"`
	// Outcome is OutcomePass, OutcomeFail or OutcomeSkip.
	Outcome string `json:"outcome"`
}

// A Summary is what a run's output says.
type Summary struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	// Failures are the failed tests, at most MaxFailures, in the order
	// they failed. A parent test that failed only because a subtest did
	// is not listed.
	Failures []Failure `json:"failures,omitempty"`
	// Ran lists how each top-level test (no subtests) ended, for a
	// caller that holds a run to a list of expected tests. Only the
	// go-test-json, cargo-test, js-test and pytest readers fill it; js-test
	// lists every test, not suites, by its joined name. A test the run never
	// reported is not in it, which is what such a caller looks for. At
	// most MaxRan; when more were reported Truncated is set.
	Ran []Result `json:"ran,omitempty"`
	// Truncated is true when a bound cut something: the input, the
	// failures kept, the tests tracked.
	Truncated bool `json:"truncated,omitempty"`
	// Unparsed counts the lines (or, for a reader of whole documents,
	// the items) that were not the format.
	Unparsed int `json:"unparsed,omitempty"`
}

type readFunc func(r io.Reader, o Options) (Summary, error)

var readers = map[string]readFunc{
	"cargo-test":   readCargoTest,
	"exit":         readExit,
	"go-test-json": readGoTestJSON,
	"js-test":      readJSTest,
	"tap":          readTAP,
	"junit":        readJUnit,
	"pytest":       readPytest,
}

// Names lists the readers, sorted.
func Names() []string {
	names := make([]string, 0, len(readers))
	for n := range readers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Read reads r with the named reader. A read error of r is returned with
// the summary of what was read before it, but for pytest, which counts it as a
// failure. An unknown name is an error.
func Read(name string, r io.Reader, o Options) (Summary, error) {
	f, ok := readers[name]
	if !ok {
		return Summary{}, fmt.Errorf("reader: no reader named %q (have %s)", name, strings.Join(Names(), ", "))
	}
	return f(r, o.withDefaults())
}

// readExit does not parse: the caller judges by the exit status.
func readExit(io.Reader, Options) (Summary, error) { return Summary{}, nil }

// limited reads at most the input bound and notes when it was cut.
type limited struct {
	r    io.Reader
	left int64
	Cut  bool
}

func newLimited(r io.Reader, max int64) *limited { return &limited{r: r, left: max} }

func (l *limited) Read(p []byte) (int, error) {
	if l.left <= 0 {
		// Is there more? One byte tells.
		var b [1]byte
		if n, _ := l.r.Read(b[:]); n > 0 {
			l.Cut = true
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// lines reads lines of bounded length.
type lines struct {
	r   *bufio.Reader
	max int
}

func newLines(r io.Reader, max int) *lines {
	return &lines{r: bufio.NewReaderSize(r, 64<<10), max: max}
}

// next returns the next line without its newline, and whether it was cut
// at the bound. The error is the reader's, io.EOF at the end.
func (l *lines) next() (line []byte, cut bool, err error) {
	var out []byte
	for {
		part, isPrefix, err := l.r.ReadLine()
		if len(part) > 0 {
			if room := l.max - len(out); len(part) <= room {
				out = append(out, part...)
			} else {
				cut = true
				if room > 0 {
					out = append(out, part[:room]...)
				}
			}
		}
		if err != nil {
			if len(out) > 0 || cut {
				return out, cut, nil
			}
			return nil, false, err
		}
		if !isPrefix {
			return out, cut, nil
		}
	}
}

// tail keeps the last max bytes written to it.
type tail struct {
	max int
	b   []byte
	cut bool
}

func (t *tail) write(s string) {
	t.b = append(t.b, s...)
	if len(t.b) > 2*t.max {
		t.b = append(t.b[:0], t.b[len(t.b)-t.max:]...)
		t.cut = true
	}
}

// Write is write, for a tail that is an io.Writer.
func (t *tail) Write(p []byte) (int, error) {
	t.write(string(p))
	return len(p), nil
}

func (t *tail) String() string {
	b := t.b
	if len(b) > t.max {
		b = b[len(b)-t.max:]
		t.cut = true
	}
	s := string(b)
	if t.cut {
		// Start at a rune boundary.
		for i := 0; i < len(s) && i < 4; i++ {
			if s[i]&0xC0 != 0x80 {
				s = s[i:]
				break
			}
		}
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > t.max {
		// Replacing invalid bytes can widen the text; keep the bound.
		s = s[len(s)-t.max:]
		for i := 0; i < len(s) && i < 4; i++ {
			if s[i]&0xC0 != 0x80 {
				s = s[i:]
				break
			}
		}
	}
	return s
}

func clean(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }
