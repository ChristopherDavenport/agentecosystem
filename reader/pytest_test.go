package reader

import (
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func pytestOut(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/pytest-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The testdata are outputs of real runs of pytest 9.2.0 with
// --junitxml=/dev/stdout, standard error merged in.
func TestPytestRecorded(t *testing.T) {
	tests := []struct {
		name                    string
		passed, failed, skipped int
		failures                []string // package|test
		output                  string   // in the first failure's
	}{
		{name: "pass", passed: 1},
		// Both tests print the start of a report and a whole passing one, which
		// pytest repeats after its own (run with -rA, which shows a passed
		// test's output too).
		{name: "printed-report", passed: 1, failed: 1, failures: []string{"tests.test_a|test_bad"}, output: "assert 0"},
		// What the tests print, and pytest repeats after the report, holds "<" and "]]>".
		{name: "failure", passed: 2, failed: 1, failures: []string{"tests.test_a|test_nf"},
			output: "assert '<x>' == ']]>"},
		{name: "capture-xml", passed: 1, failed: 1, failures: []string{"tests.test_a|test_xml"}, output: "assert 0"},
		{name: "skip-xfail", passed: 1, failed: 1, skipped: 2, failures: []string{"tests.test_a|test_xps"}},
		{name: "setup-error", passed: 1, failed: 1, failures: []string{"tests.test_a|test_x"}, output: "failed on setup"},
		// A test that failed and then failed to tear down is two cases.
		{name: "teardown-error", failed: 2, failures: []string{"tests.test_a|test_x", "tests.test_a|test_x"}},
		{name: "import-error", failed: 1, failures: []string{"pytest|tests.test_imp"}, output: "collection failure"},
		{name: "conftest-error", failed: 1, failures: []string{"|"}, output: "boom conftest\n[no report of the tests in the output]"},
		{name: "no-tests", failed: 1, failures: []string{"|"}, output: "[no test was reported]"},
		{name: "os-exit", failed: 1, failures: []string{"|"}, output: "[no report of the tests in the output]"},
		{name: "killed", failed: 1, failures: []string{"|"}, output: "[no report of the tests in the output]"},
		// pytest-rerunfailures writes an empty case for each attempt that is run
		// again, which junit's counting takes for a pass: pytest says 3 passed.
		{name: "reruns", passed: 8, failed: 2,
			failures: []string{"tests.test_a|test_1_bad", "tests.test_a|test_3_bad"}},
		{name: "ids", passed: 5},
		// pytest.exit(returncode=0) in a test writes a case with no name, and the
		// exit status is 0 though the run stopped there.
		{name: "early-exit", passed: 1, failed: 1, failures: []string{"|"}, output: "[the run was ended early]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("pytest", strings.NewReader(pytestOut(t, tt.name)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s.Passed != tt.passed || s.Failed != tt.failed || s.Skipped != tt.skipped || s.Truncated || s.Unparsed != 0 {
				t.Fatalf("passed %d, failed %d, skipped %d, truncated %v, unparsed %d", s.Passed, s.Failed, s.Skipped, s.Truncated, s.Unparsed)
			}
			var failures []string
			for _, f := range s.Failures {
				failures = append(failures, f.Package+"|"+f.Test)
			}
			if !slices.Equal(failures, tt.failures) {
				t.Errorf("failures = %q, want %q", failures, tt.failures)
			}
			if tt.output != "" && !strings.Contains(s.Failures[0].Output, tt.output) {
				t.Errorf("output %q lacks %q", s.Failures[0].Output, tt.output)
			}
		})
	}
}

// A report that cannot be read is a failure of no test, never an error.
func TestPytestReportThatCannotBeRead(t *testing.T) {
	pass := pytestOut(t, "pass")
	start := strings.Index(pass, pytestStart)
	end := strings.Index(pass, "</testsuites>")
	tests := []struct {
		name, in, note string
		passed         int
	}{
		{"nothing printed", "", "[no report of the tests in the output]", 0},
		{"cut after a case", pass[:end], "[the report of the tests could not be read]", 1},
		{"cut at the start", pass[:start+len(pytestStart)], "[the report of the tests could not be read]", 0},
		// The first report is the one: a whole one after it does not stand for
		// it. The walk reads on, so its case is counted.
		{"a whole one after a cut one", pytestStart + "><testsuite><nope>" + pass, "[the report of the tests could not be read]", 1},
		{"broken", pytestStart + "><testsuite><nope></testsuite></testsuites>", "[the report of the tests could not be read]", 0},
		{"nested too deep", pytestStart + ">" + strings.Repeat("<a>", 100), "[the report of the tests could not be read]", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("pytest", strings.NewReader(tt.in), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s.Passed != tt.passed || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Test != "" || !strings.HasSuffix(s.Failures[0].Output, tt.note) {
				t.Fatalf("summary = %+v", s)
			}
		})
	}
}

func TestPytestBounds(t *testing.T) {
	pass := pytestOut(t, "pass")
	// The report is found wherever the reads divide it.
	for name, r := range map[string]io.Reader{
		"byte by byte": iotest.OneByteReader(strings.NewReader(pass)),
		"after a lot":  strings.NewReader(strings.Repeat("<?xml <", 20<<10) + pass),
		"with more":    strings.NewReader(pass + strings.Repeat("x", 200<<10) + pytestStart + "><nope>"),
	} {
		s, err := Read("pytest", r, Options{})
		if err != nil || s.Passed != 1 || s.Failed != 0 || s.Truncated {
			t.Errorf("%s: summary = %+v, %v", name, s, err)
		}
	}
	// Output cut after the report is only truncated; cut inside it, or before it,
	// the run does not pass.
	end := strings.Index(pass, "</testsuites>") + len("</testsuites>")
	s, _ := Read("pytest", strings.NewReader(pass), Options{MaxInputBytes: int64(end)})
	if !s.Truncated || s.Passed != 1 || s.Failed != 0 {
		t.Errorf("cut after the report: %+v", s)
	}
	for name, max := range map[string]int{"inside": end - 1, "before": 10} {
		s, _ := Read("pytest", strings.NewReader(pass), Options{MaxInputBytes: int64(max)})
		if !s.Truncated || s.Failed != 1 || !strings.HasSuffix(s.Failures[0].Output, "[the output is longer than what is read]") {
			t.Errorf("cut %s the report: %+v", name, s)
		}
	}
	s, _ = Read("pytest", strings.NewReader(pytestOut(t, "reruns")), Options{MaxFailures: 1})
	if !s.Truncated || s.Failed != 2 || len(s.Failures) != 1 {
		t.Errorf("bounded: %+v", s)
	}
	// A source that fails is a failure and no error, wherever it fails.
	broken := errors.New("broken")
	for name, read := range map[string]string{"after the report": pass, "inside it": pass[:end-1], "before it": ""} {
		s, err := Read("pytest", io.MultiReader(strings.NewReader(read), iotest.ErrReader(broken)), Options{})
		if err != nil || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Test != "" {
			t.Errorf("a source failing %s: %+v, %v", name, s, err)
		}
	}
}

// Ran has a test once whatever its parameters, with the worst outcome, and a
// file that was not read as a result with no test.
func TestPytestRan(t *testing.T) {
	for name, want := range map[string][]Result{
		"pass":           {{"tests.test_a", "test_ok", OutcomePass}},
		"teardown-error": {{"tests.test_a", "test_x", OutcomeFail}},
		"import-error":   {{"tests.test_imp", "", OutcomeFail}},
	} {
		s, _ := Read("pytest", strings.NewReader(pytestOut(t, name)), Options{})
		if !slices.Equal(s.Ran, want) {
			t.Errorf("%s: ran %+v, want %+v", name, s.Ran, want)
		}
	}
	report := pytestStart + `><testsuite name="pytest">` +
		`<testcase classname="t.test_a" name="test_p[1]"/><testcase classname="t.test_a" name="test_p[a[2]]"><skipped/></testcase>` +
		`<testcase classname="t.test_a.TestC" name="test_p"/><testcase classname="" name="t.test_b"><skipped/></testcase></testsuite></testsuites>`
	s, _ := Read("pytest", strings.NewReader(report), Options{})
	if want := []Result{{"t.test_a", "test_p", OutcomeSkip}, {"t.test_a.TestC", "test_p", OutcomePass}, {"t.test_b", "", OutcomeSkip}}; !slices.Equal(s.Ran, want) || s.Passed != 2 || s.Skipped != 2 {
		t.Errorf("ran %+v of %+v", s.Ran, s)
	}
	if s, _ := Read("pytest", strings.NewReader(report), Options{MaxRan: 2}); !s.Truncated || len(s.Ran) != 2 {
		t.Errorf("bounded: %+v", s)
	}
}
