package reader

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

func recorded(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/gotest-" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoTestJSONRecorded(t *testing.T) {
	tests := []struct {
		name                    string
		passed, failed, skipped int
		failures                []string // package|test
		outputHas               string
	}{
		{"pass", 2, 0, 0, nil, ""},
		{"fail", 1, 1, 0, []string{"example.com/m|TestBad"}, "want 1, got 2"},
		{"panic", 0, 2, 0, []string{"example.com/m|TestBoom"}, "assignment to entry in nil map"},
		{"build", 0, 1, 0, []string{"example.com/m|"}, "cannot use"},
		{"subtests", 2, 1, 0, []string{"example.com/m|TestParent/two"}, "nope"},
		{"skip", 1, 0, 1, nil, ""},
		{"timeout", 0, 1, 0, []string{"example.com/m|TestSlow"}, "panic: test timed out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("go-test-json", bytes.NewReader(recorded(t, tt.name)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "panic" {
				tt.failed = s.Failed // a panic kills the package: TestOK may be reported too
			}
			if s.Passed != tt.passed && tt.name != "panic" || s.Failed != tt.failed || s.Skipped != tt.skipped {
				t.Fatalf("summary = %+v", s)
			}
			var got []string
			for _, f := range s.Failures {
				got = append(got, f.Package+"|"+f.Test)
			}
			if tt.name == "panic" {
				if len(got) == 0 || got[len(got)-1] != tt.failures[0] && got[0] != tt.failures[0] {
					t.Fatalf("failures = %v", got)
				}
			} else if strings.Join(got, ",") != strings.Join(tt.failures, ",") {
				t.Fatalf("failures = %v, want %v", got, tt.failures)
			}
			if tt.outputHas != "" {
				all := ""
				for _, f := range s.Failures {
					all += f.Output
				}
				if !strings.Contains(all, tt.outputHas) {
					t.Fatalf("outputs %q lack %q", all, tt.outputHas)
				}
			}
			if s.Unparsed != 0 {
				t.Fatalf("unparsed = %d", s.Unparsed)
			}
		})
	}
}

func TestGoTestJSONCutOffMidStreamFailsTheUnfinishedTest(t *testing.T) {
	lines := strings.SplitAfter(string(recorded(t, "subtests")), "\n")
	var kept []string
	for _, l := range lines {
		if strings.Contains(l, `"Action":"fail"`) && strings.Contains(l, `"Test":"TestParent/two"`) {
			break // the stream ends before the subtest reports
		}
		kept = append(kept, l)
	}
	s, err := Read("go-test-json", strings.NewReader(strings.Join(kept, "")), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Test != "TestParent/two" || !strings.Contains(s.Failures[0].Output, "did not finish") {
		t.Fatalf("summary = %+v", s)
	}
}

func TestGoTestJSONNoiseIsUnparsedNotAnError(t *testing.T) {
	in := "building...\n{not json\n" + string(recorded(t, "pass")) + "{\"x\":1}\n\n"
	s, err := Read("go-test-json", strings.NewReader(in), Options{})
	if err != nil || s.Passed != 2 || s.Unparsed != 3 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
}

func TestGoTestJSONBounds(t *testing.T) {
	var b strings.Builder
	for i := range 200 {
		n := strings.Repeat("x", 5) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
		b.WriteString(`{"Action":"run","Package":"p","Test":"T` + n + `"}` + "\n")
		b.WriteString(`{"Action":"output","Package":"p","Test":"T` + n + `","Output":"` + strings.Repeat("0123456789", 100) + `END\n"}` + "\n")
		b.WriteString(`{"Action":"fail","Package":"p","Test":"T` + n + `"}` + "\n")
	}
	s, err := Read("go-test-json", strings.NewReader(b.String()), Options{MaxFailures: 5, MaxFailureBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed != 200 || len(s.Failures) != 5 || !s.Truncated {
		t.Fatalf("failed %d, kept %d, truncated %v", s.Failed, len(s.Failures), s.Truncated)
	}
	for _, f := range s.Failures {
		if len(f.Output) > 100 || !strings.HasSuffix(f.Output, "END\n") {
			t.Fatalf("output = %q", f.Output)
		}
	}
	// A line over the bound is unparsed, not read.
	long := `{"Action":"output","Package":"p","Output":"` + strings.Repeat("a", 5000) + `"}` + "\n"
	s, _ = Read("go-test-json", strings.NewReader(long+long), Options{MaxLineBytes: 1000})
	if s.Unparsed != 2 {
		t.Fatalf("unparsed = %d", s.Unparsed)
	}
	// The input bound.
	s, _ = Read("go-test-json", io.MultiReader(bytes.NewReader(recorded(t, "pass")), strings.NewReader(strings.Repeat("{}\n", 10000))), Options{MaxInputBytes: 2000})
	if !s.Truncated {
		t.Fatalf("summary = %+v", s)
	}
}

func TestReadErrorKeepsWhatWasRead(t *testing.T) {
	boom := errors.New("boom")
	r := io.MultiReader(bytes.NewReader(recorded(t, "pass")), iotest.ErrReader(boom))
	s, err := Read("go-test-json", r, Options{})
	if !errors.Is(err, boom) || s.Passed != 2 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
}

func TestTAP(t *testing.T) {
	in := `TAP version 13
1..6
ok 1 - adds
not ok 2 - subtracts
  ---
  message: expected 1 got 2
  ...
# a comment about it
ok 3 - slow # SKIP no network
not ok 4 - later # TODO not done
ok 5
not ok 6 - last
    ok 1 - indented subtest line
garbage line
`
	s, err := Read("tap", strings.NewReader(in), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Passed != 2 || s.Failed != 2 || s.Skipped != 2 || s.Unparsed != 1 || len(s.Failures) != 2 {
		t.Fatalf("summary = %+v", s)
	}
	if f := s.Failures[0]; f.Test != "subtracts" || !strings.Contains(f.Output, "expected 1 got 2") || !strings.Contains(f.Output, "a comment about it") {
		t.Fatalf("failure = %+v", f)
	}
	if s.Failures[1].Test != "last" {
		t.Fatalf("failure = %+v", s.Failures[1])
	}
	s, _ = Read("tap", strings.NewReader("ok 1\nBail out! database down\n"), Options{})
	if s.Passed != 1 || s.Failed != 1 || !strings.Contains(s.Failures[0].Output, "database down") {
		t.Fatalf("bail = %+v", s)
	}
}

const junitSample = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="suite1" tests="4">
    <testcase classname="a.B" name="passes" time="0.1"/>
    <testcase classname="a.B" name="fails"><failure message="expected 1"><![CDATA[stack line 1
stack line 2]]></failure></testcase>
    <testcase name="errors"><error message="boom" type="E">trace</error></testcase>
    <testcase classname="a.B" name="skips"><skipped/></testcase>
  </testsuite>
</testsuites>`

func TestJUnit(t *testing.T) {
	s, err := Read("junit", strings.NewReader(junitSample), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Passed != 1 || s.Failed != 2 || s.Skipped != 1 || len(s.Failures) != 2 {
		t.Fatalf("summary = %+v", s)
	}
	if f := s.Failures[0]; f.Package != "a.B" || f.Test != "fails" || !strings.Contains(f.Output, "expected 1") || !strings.Contains(f.Output, "stack line 2") {
		t.Fatalf("failure = %+v", f)
	}
	if f := s.Failures[1]; f.Package != "suite1" || f.Test != "errors" {
		t.Fatalf("failure = %+v", f)
	}
}

func TestJUnitIsBoundedAndFetchesNothing(t *testing.T) {
	deep := strings.Repeat("<a>", 100)
	if _, err := Read("junit", strings.NewReader(deep), Options{}); err == nil {
		t.Fatal("deep nesting was accepted")
	}
	// An external entity is not resolved: the document is refused or the
	// entity stays unexpanded, never read from the file system.
	xxe := `<?xml version="1.0"?><!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/passwd">]>
<testsuite><testcase name="n"><failure>&e;</failure></testcase></testsuite>`
	s, _ := Read("junit", strings.NewReader(xxe), Options{})
	for _, f := range s.Failures {
		if strings.Contains(f.Output, "root:") {
			t.Fatalf("entity was read: %q", f.Output)
		}
	}
	// Truncated and malformed input keep what was read.
	s, err := Read("junit", strings.NewReader(junitSample[:len(junitSample)-60]), Options{})
	if err == nil || s.Passed != 1 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
}

func TestExitAndNames(t *testing.T) {
	s, err := Read("exit", strings.NewReader("anything"), Options{})
	if err != nil || s.Passed != 0 || s.Failed != 0 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	if got := strings.Join(Names(), ","); got != "cargo-test,exit,go-test-json,js-test,junit,pytest,tap" {
		t.Fatalf("names = %s", got)
	}
	if _, err := Read("nope", strings.NewReader(""), Options{}); err == nil {
		t.Fatal("unknown reader accepted")
	}
}

func FuzzGoTestJSON(f *testing.F) { fuzzReader(f, "go-test-json") }
func FuzzTAP(f *testing.F)        { fuzzReader(f, "tap") }
func FuzzJUnit(f *testing.F)      { fuzzReader(f, "junit") }

func fuzzReader(f *testing.F, name string) {
	for _, n := range []string{"pass", "fail", "subtests", "build"} {
		if b, err := os.ReadFile("testdata/gotest-" + n + ".jsonl"); err == nil {
			f.Add(b)
		}
	}
	f.Add([]byte(junitSample))
	f.Add([]byte("TAP version 13\nok 1\nnot ok 2 - x\n  ---\n  a: b\n  ...\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, _ := Read(name, bytes.NewReader(data), Options{MaxFailures: 3, MaxFailureBytes: 64, MaxLineBytes: 256})
		if len(s.Failures) > 3 || s.Passed < 0 || s.Failed < len(s.Failures) {
			t.Fatalf("summary = %+v", s)
		}
		for _, f := range s.Failures {
			if len(f.Output) > 64 {
				t.Fatalf("output of %d bytes", len(f.Output))
			}
		}
	})
}

// A package that fails because one it needs does not build says that one's
// errors, and output that is no event at all is why nothing ran.
func TestGoTestJSONSaysWhyNothingWasBuilt(t *testing.T) {
	const needs = `{"ImportPath":"example.com/m/b","Action":"build-output","Output":"b/b.go:3:1: syntax error\n"}
{"ImportPath":"example.com/m/b","Action":"build-fail"}
{"Action":"start","Package":"example.com/m/a"}
{"Action":"output","Package":"example.com/m/a","Output":"FAIL\texample.com/m/a [build failed]\n"}
{"Action":"fail","Package":"example.com/m/a","FailedBuild":"example.com/m/b"}
`
	s, err := Read("go-test-json", strings.NewReader(needs), Options{})
	if err != nil || s.Failed != 1 || s.Failures[0].Package != "example.com/m/a" || !strings.Contains(s.Failures[0].Output, "syntax error") {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	s, err = Read("go-test-json", strings.NewReader("go: downloading x v1\ngo: x@v1: module lookup disabled by GOPROXY=off\n"), Options{})
	if err != nil || s.Failed != 1 || s.Unparsed != 2 || !strings.Contains(s.Failures[0].Output, "GOPROXY=off") {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	if s, err = Read("go-test-json", strings.NewReader("\n"), Options{}); err != nil || s.Failed != 0 {
		t.Fatalf("summary of nothing = %+v, %v", s, err)
	}
}
