package reader

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

const (
	maxLiveTests = 10000  // tests tracked at once, each with output kept
	maxFailedSet = 100000 // failed names remembered to tell leaves from parents
)

type testEvent struct {
	// ImportPath is set on the build events of newer toolchains.
	ImportPath string
	Action     string
	Package    string
	Test       string
	Output     string
	// FailedBuild is the ImportPath of the build a failed package failed by:
	// its own, or that of a package it needs.
	FailedBuild string
}

type testKey struct{ pkg, test string }

type testState struct{ out *tail }

// readGoTestJSON reads `go test -json` output (test2json events). Lines
// that are not events, such as what a build printed before the stream,
// are counted in Unparsed; output that holds no event at all is a Failure with
// neither, whose Output is what go said. A package that failed with no failed test (a
// build error of its own or of a package it needs, a panic, a timeout) is a
// Failure with no Test. A test that
// started and never ended, as when the run was killed, is a failure too.
func readGoTestJSON(r io.Reader, o Options) (Summary, error) {
	var s Summary
	in := newLimited(r, o.MaxInputBytes)
	ls := newLines(in, o.MaxLineBytes)

	live := map[testKey]*testState{}
	pkgOut := map[string]*tail{}
	pkgFailedTests := map[string]bool{}
	buildOut := map[string]*tail{} // what a build printed, by package
	var failedOrder []testKey
	failedSet := map[testKey]string{} // name -> output kept ("" when dropped)
	var pkgFails []Failure
	var readErr error
	events, said := false, &tail{max: o.MaxFailureBytes} // what is no event

	for {
		line, cut, err := ls.next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev testEvent
		if cut || line[0] != '{' || json.Unmarshal(line, &ev) != nil || ev.Action == "" {
			s.Unparsed++
			said.write(string(line) + "\n")
			continue
		}
		events = true
		ev.Output = clean(ev.Output)
		k := testKey{ev.Package, ev.Test}
		switch ev.Action {
		case "build-output":
			// The package a build event names is its import path, without
			// the " [pkg.test]" suffix a test binary has.
			p, _, _ := strings.Cut(ev.ImportPath, " [")
			if p == "" {
				continue
			}
			t := buildOut[p]
			if t == nil {
				if len(buildOut) >= maxLiveTests {
					s.Truncated = true
					continue
				}
				t = &tail{max: o.MaxFailureBytes}
				buildOut[p] = t
			}
			t.write(ev.Output)
		case "build-fail":
		case "run":
			if ev.Test != "" && len(live) < maxLiveTests {
				live[k] = &testState{out: &tail{max: o.MaxFailureBytes}}
			} else if ev.Test != "" {
				s.Truncated = true
			}
		case "output":
			if ev.Test == "" {
				t := pkgOut[ev.Package]
				if t == nil {
					t = &tail{max: o.MaxFailureBytes}
					pkgOut[ev.Package] = t
				}
				t.write(ev.Output)
			} else if st := live[k]; st != nil {
				st.out.write(ev.Output)
			}
		case "pass", "skip", "fail":
			if ev.Test == "" {
				if ev.Action == "fail" && !pkgFailedTests[ev.Package] {
					f := Failure{Package: ev.Package}
					out := &tail{max: o.MaxFailureBytes}
					built, _, _ := strings.Cut(ev.FailedBuild, " [")
					if t := buildOut[cmp.Or(built, ev.Package)]; t != nil {
						out.write(t.String())
					}
					if t := pkgOut[ev.Package]; t != nil {
						out.write(t.String())
					}
					f.Output = out.String()
					pkgFails = append(pkgFails, f)
				}
				delete(pkgOut, ev.Package)
				continue
			}
			st := live[k]
			delete(live, k)
			if !strings.Contains(ev.Test, "/") {
				if len(s.Ran) < o.MaxRan {
					s.Ran = append(s.Ran, Result{Package: ev.Package, Test: ev.Test, Outcome: ev.Action})
				} else {
					s.Truncated = true
				}
			}
			switch ev.Action {
			case "pass":
				s.Passed++
			case "skip":
				s.Skipped++
			case "fail":
				pkgFailedTests[ev.Package] = true
				if len(failedSet) >= maxFailedSet {
					s.Truncated = true
					continue
				}
				out := ""
				if st != nil {
					out = st.out.String()
				}
				failedOrder = append(failedOrder, k)
				failedSet[k] = out
			}
		}
	}
	if in.Cut {
		s.Truncated = true
	}
	if !events && s.Unparsed > 0 {
		pkgFails = append(pkgFails, Failure{Output: said.String()})
	}

	// Tests that never ended: the run was cut off. In name order, so a
	// run reports the same way twice.
	var unfinished []testKey
	for k := range live {
		unfinished = append(unfinished, k)
	}
	slices.SortFunc(unfinished, func(a, b testKey) int {
		if c := strings.Compare(a.pkg, b.pkg); c != 0 {
			return c
		}
		return strings.Compare(a.test, b.test)
	})
	for _, k := range unfinished {
		if len(failedSet) >= maxFailedSet {
			s.Truncated = true
			break
		}
		pkgFailedTests[k.pkg] = true
		failedOrder = append(failedOrder, k)
		live[k].out.write("\n[the test did not finish: the output ended]")
		failedSet[k] = live[k].out.String()
	}

	// A parent that failed through a subtest is not a failure of its own.
	parents := map[testKey]bool{}
	for _, k := range failedOrder {
		parts := strings.Split(k.test, "/")
		for i := 1; i < len(parts); i++ {
			parents[testKey{k.pkg, strings.Join(parts[:i], "/")}] = true
		}
	}
	for _, k := range failedOrder {
		if parents[k] {
			continue
		}
		s.Failed++
		if len(s.Failures) < o.MaxFailures {
			s.Failures = append(s.Failures, Failure{Package: k.pkg, Test: k.test, Output: failedSet[k]})
		} else {
			s.Truncated = true
		}
	}
	for _, f := range pkgFails {
		if pkgFailedTests[f.Package] {
			continue // its failing tests say why
		}
		s.Failed++
		if len(s.Failures) < o.MaxFailures {
			s.Failures = append(s.Failures, f)
		} else {
			s.Truncated = true
		}
	}
	return s, readErr
}
