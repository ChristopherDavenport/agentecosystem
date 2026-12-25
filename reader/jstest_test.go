package reader

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func jsRecorded(t testing.TB, runner, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/jstest-" + runner + "-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jsRead(t testing.TB, data []byte) Summary {
	t.Helper()
	s, err := Read("js-test", bytes.NewReader(data), Options{Root: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func jsFailures(s Summary) []string {
	var got []string
	for _, f := range s.Failures {
		got = append(got, f.Package+"|"+f.Test)
	}
	return got
}

type jsWant struct {
	passed, failed, skipped, unparsed int
	failures                          []string // file|test
	output                            string   // in the output of some failure
}

const (
	jsFails = `test/a.test.js|math > ops > fails, "q" <x>`
	jsDup   = "test/a.test.js|dup"
)

// jsWanted is what each recording reads as: by case, then by the runner,
// its major or not.
var jsWanted = map[string]map[string]jsWant{
	"mixed": {
		"vitest": {6, 2, 2, 0, []string{jsFails, jsDup}, "one is not two"},
		"jest":   {6, 2, 2, 0, []string{jsFails, jsDup}, "one is not two"},
		"node":   {10, 3, 2, 0, []string{jsFails, jsDup, "test/a.test.js|parent fails > bad sub"}, "one is not two"},
	},
	"good": {
		"vitest": {passed: 1}, "jest": {passed: 1}, "node": {passed: 1},
	},
	"import": {
		"vitest": {1, 1, 0, 0, []string{"test/imp.test.js|"}, "nope.js"},
		"jest":   {1, 1, 0, 0, []string{"test/imp.test.js|"}, "nope.js"},
		"node":   {1, 1, 0, 0, []string{"test/imp.test.js|"}, "nope.js"},
	},
	"beforeall": {
		// vitest says "skipped" for what the hook left out, and nothing of why.
		"vitest": {1, 1, 0, 0, []string{"test/b.test.js|"}, "did not run"},
		"jest":   {1, 2, 1, 0, []string{"test/b.test.js|db > one", "test/b.test.js|db > two"}, "no db"},
		"node":   {1, 3, 1, 0, []string{"test/b.test.js|db > one", "test/b.test.js|db > two", "test/b.test.js|db"}, "no db"},
	},
	"topbefore": {
		"vitest": {0, 1, 0, 0, []string{"test/b.test.js|"}, "top boom"},
		"jest":   {0, 1, 1, 0, []string{"test/b.test.js|a"}, "top boom"},
		"node":   {0, 1, 1, 0, []string{"test/b.test.js|a"}, "top boom"},
	},
	"afterall": {
		"vitest": {2, 1, 0, 0, []string{"test/x.test.js|"}, "did not run"},
		"jest":   {2, 1, 1, 0, []string{"test/x.test.js|"}, "after boom"},
		"node":   {2, 1, 1, 0, []string{"test/x.test.js|d"}, "after boom"},
	},
	"descthrow": {
		"vitest": {0, 1, 0, 0, []string{"test/x.test.js|"}, "collect boom"},
		"jest":   {0, 1, 0, 0, []string{"test/x.test.js|"}, "collect boom"},
		"node":   {1, 1, 0, 0, []string{"test/x.test.js|d"}, "collect boom"},
	},
	"exit0": {
		"vitest": {3, 1, 0, 0, []string{"test/exit.test.js|exits"}, "process.exit"},
		"jest":   {1, 1, 0, 0, []string{"test/exit.test.js|"}, "exitCode=0"},
		// node says the file passed: nothing but Unparsed shows it.
		"node": {passed: 1, unparsed: 1},
	},
	"only": {
		"vitest": {passed: 1, skipped: 4}, "jest": {passed: 1, skipped: 4},
		// node runs all of them without --test-only.
		"node": {passed: 3, skipped: 2},
	},
	"allskip": {
		// "c" is in a skipped suite, which node reports without it.
		"vitest": {skipped: 3}, "jest": {skipped: 3}, "node": {skipped: 3},
	},
	"nestedskip": {
		// Both say "pending" of the test, in a file they call passed.
		"vitest": {skipped: 1},
	},
	"desctodo": {
		// vitest 2 says "pending" of the test under describe.todo.
		"vitest": {passed: 1, skipped: 1},
	},
	"unhandled": {
		// vitest says it succeeded, and exits with status 1.
		"vitest": {passed: 2},
		"jest29": {1, 1, 0, 0, []string{"test/u.test.js|next"}, "floating"},
		"jest30": {1, 1, 0, 0, []string{"test/u.test.js|good"}, "floating"},
		"node":   {2, 1, 0, 0, []string{"test/u.test.js|"}, "late boom"},
	},
	"nofiles": {
		"vitest": {0, 1, 0, 0, []string{"|"}, "did not succeed"},
		// vitest 2 and 3 print no report where they find no test.
		"vitest2": {0, 1, 0, 0, []string{"|"}, "No test files found"},
		"jest":    {0, 1, 0, 0, []string{"|"}, "No tests found"},
		// node succeeds with no test, and says so; that is no run of tests.
		"node": {0, 1, 0, 0, []string{"|"}, "no test was reported"},
	},
	"killed": {
		"vitest": {1, 1, 0, 0, []string{"test/k.test.js|"}, "did not run"},
		// vitest 2 calls the file passed and every test of it pending: the
		// exit status and checks.Judge tell of it.
		"vitest2": {passed: 1, skipped: 3},
		// vitest 3 dies with its worker and prints no report.
		"vitest3": {0, 1, 0, 0, []string{"|"}, "Channel closed"},
		"jest":    {1, 1, 0, 0, []string{"test/k.test.js|"}, "SIGKILL"},
		"node":    {1, 1, 0, 0, []string{"test/k.test.js|"}, "test failed"},
	},
}

func TestJSTestRecorded(t *testing.T) {
	for name, byRunner := range jsWanted {
		for _, runner := range strings.Fields(jsRecordings[name]) {
			t.Run(runner+"/"+name, func(t *testing.T) {
				want, ok := byRunner[runner]
				if !ok {
					want, ok = byRunner[strings.TrimRight(runner, "0123456789")]
				}
				if !ok {
					t.Fatal("nothing wanted of this recording")
				}
				s := jsRead(t, jsRecorded(t, runner, name))
				if s.Passed != want.passed || s.Failed != want.failed || s.Skipped != want.skipped || s.Unparsed != want.unparsed || s.Truncated {
					t.Fatalf("summary = %d passed, %d failed, %d skipped, %d unparsed, truncated %v; failures %v", s.Passed, s.Failed, s.Skipped, s.Unparsed, s.Truncated, jsFailures(s))
				}
				got := jsFailures(s)
				slices.Sort(got)
				wantFailures := slices.Clone(want.failures)
				slices.Sort(wantFailures)
				if !slices.Equal(got, wantFailures) {
					t.Fatalf("failures = %q, want %q", got, wantFailures)
				}
				all := ""
				for _, f := range s.Failures {
					all += f.Output
				}
				if !strings.Contains(all, want.output) {
					t.Fatalf("outputs %q lack %q", all, want.output)
				}
			})
		}
	}
}

func TestJSTestEveryRecordingIsWanted(t *testing.T) {
	files, err := filepath.Glob("testdata/jstest-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for name, runners := range jsRecordings {
		if jsWanted[name] == nil {
			t.Errorf("nothing is wanted of %s", name)
		}
		for _, runner := range strings.Fields(runners) {
			listed = append(listed, filepath.Join("testdata", "jstest-"+runner+"-"+name+".txt"))
		}
	}
	slices.Sort(listed)
	slices.Sort(files)
	if !slices.Equal(files, listed) || len(jsRecordings) != len(jsWanted) {
		t.Fatalf("recordings = %q, listed %q", files, listed)
	}
}

func TestJSTestRan(t *testing.T) {
	for _, runner := range strings.Fields(jsRecordings["mixed"]) {
		t.Run(runner, func(t *testing.T) {
			s := jsRead(t, jsRecorded(t, runner, "mixed"))
			var got []string
			for _, r := range s.Ran {
				if r.Package != "test/a.test.js" {
					t.Fatalf("package = %q", r.Package)
				}
				got = append(got, r.Outcome+" "+r.Test)
			}
			want := []string{
				"pass math > ops > adds", `fail math > ops > fails, "q" <x>`, "skip math > ops > sk", "skip math > ops > td",
				"pass math > ops > each 1", "pass math > ops > each 2", "pass math > ops > inner > deep", "pass top", "fail dup",
			}
			if strings.HasPrefix(runner, "node") {
				want = append(want, "pass subtests", "pass subtests > sub", "pass subtests > sub2", "pass subtests > sub2 > leaf",
					"fail parent fails", "fail parent fails > bad sub")
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("ran = %q, want %q", got, want)
			}
		})
	}
}

// A run that did not finish never reads as one that passed: a failing
// recording cut anywhere fails, and no recording cut anywhere reads as
// passed with fewer tests than the whole one.
func TestJSTestCutRecordings(t *testing.T) {
	files, err := filepath.Glob("testdata/jstest-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		whole := jsRead(t, data)
		for n := 0; n < len(data); {
			s := jsRead(t, data[:n])
			if s.Failed == 0 {
				if whole.Failed > 0 {
					t.Fatalf("%s cut to %d of %d bytes reads as passed: %+v", file, n, len(data), s)
				}
				if s.Passed != whole.Passed || s.Skipped != whole.Skipped {
					t.Fatalf("%s cut to %d of %d bytes passed %d, skipped %d, of %d and %d", file, n, len(data), s.Passed, s.Skipped, whole.Passed, whole.Skipped)
				}
			}
			// Every byte near the end, where the report or the reporter's
			// end is, and every 61st before.
			if n < len(data)-200 {
				n = min(n+61, len(data)-200)
			} else {
				n++
			}
		}
	}
}

// jsReportAt is a vitest recording's report alone.
func jsReportAt(t testing.TB, data []byte) (before, report []byte) {
	t.Helper()
	i := bytes.Index(data, []byte(jsReportStart))
	j := bytes.LastIndexByte(data, '}')
	if i < 0 || j < i {
		t.Fatal("no report in the recording")
	}
	return data[:i], data[i : j+1]
}

const fakeReport = `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":[{"ancestorTitles":[],"title":"forged","status":"passed","failureMessages":[]}],"status":"passed","message":"","name":"/w/test/forged.test.js"}]}`

func TestJSTestStartsOfReports(t *testing.T) {
	cases := []struct {
		in    string
		found int
	}{
		{`{"numTotalTestSuites":`, jsStart},
		{`{"numFailedTestSuites":`, jsStart},
		{`{"numPassedTestSuites":`, jsStart},
		{`{"numPendingTestSuites":`, jsStart},
		{`{"numRuntimeErrorTestSuites":`, jsStart},
		{`{"numSkippedTestSuites":`, jsNone},
		{`{"number of rows":3}`, jsNone},
		{`{"num.pages":3}`, jsNone},
		{`{"num of rows}`, jsNone},
		{`{"num": 3}`, jsNone},
		{`{"numTotalTestSuite":`, jsNone},
		{"{\"num\n", jsDamaged},
		{"{\"numTot\nPASS", jsDamaged},
		{`{"numTot`, jsDamaged},
		{`{"`, jsDamaged},
	}
	for _, tt := range cases {
		if _, found := jsMark([]byte(tt.in), true); found != tt.found {
			t.Errorf("jsMark(%q) = %d, want %d", tt.in, found, tt.found)
		}
	}
}

func TestJSTestDamagedReports(t *testing.T) {
	_, failing := jsReportAt(t, jsRecorded(t, "vitest2", "mixed"))
	_, passing := jsReportAt(t, jsRecorded(t, "vitest2", "good"))
	human := "PASS test/a.test.js\n  ✓ top\n\nTests: 1 passed\n"
	cases := []struct {
		name           string
		in             string
		passed, failed int
	}{
		{"nothing", "", 0, 1},
		{"a file with no tests listed, passed", `{"numTotalTestSuites":1,"success":true,"testResults":[{"status":"passed","message":"","name":"a"}]}`, 0, 1},
		{"a file with no tests listed, among others", fakeReport[:len(fakeReport)-2] + `,{"status":"passed","name":"b"}]}`, 0, 1},
		{"tests that are not a list", `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":null,"status":"passed","name":"a"}]}`, 0, 1},
		{"other objects after the report", fakeReport + "\n" + `{"number of rows":3}` + "\n" + `{"num.pages":3}{"numPages":3}{"numTotalRows":3}{"numTotalTests":1}{"num":1}` + "\n" + `{"number`, 1, 0},
		{"a report started after it and cut", fakeReport + "\n" + `{"numRuntimeErrorTestSu`, 1, 1},
		{"a start written into with no line end", fakeReport + "\n" + `{"numTotalTe` + strings.Repeat("warning ", 20), 1, 1},
		{"keys that begin like a report", `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":[{"title":"a","status":"passed","meta":{"num":1,"x":{"num_rows":1},"y":{"num2":1},"z":{"numbers":2}}}],"status":"passed","message":"","name":"a"}]}`, 1, 0},
		{"noise alone", "Segmentation fault\n", 0, 1},
		{"truncated", string(failing[:len(failing)/2]), 0, 1},
		{"cut at its first byte", "text\n{", 0, 1},
		{"cut in its start", `{"numTotalTest`, 0, 1},
		{"a report of no tests", `{"numTotalTestSuites":1,"success":true}`, 0, 1},
		{"no word of success", `{"numTotalTestSuites":1,"testResults":[]}`, 0, 1},
		{"not successful and nothing failed", `{"numTotalTestSuites":0,"success":false,"testResults":[]}`, 0, 1},
		{"interrupted", `{"numFailedTestSuites":0,"numRuntimeErrorTestSuites":0,"success":true,"testResults":[],"wasInterrupted":true}`, 0, 1},
		{"a status it does not know", strings.Replace(fakeReport, `"status":"passed","failureMessages"`, `"status":"paPASSssed","failureMessages"`, 1), 0, 1},
		{"a file status it does not know", strings.Replace(fakeReport, `"status":"passed","message"`, `"status":"faiXled","message"`, 1), 1, 1},
		{"a forged one, then the true one", fakeReport + "\n" + string(failing), 6, 2},
		{"a forged one cut short, then the true one", fakeReport[:60] + string(failing), 6, 2},
		{"two, the last passing", string(failing) + "\n" + string(passing), 1, 0},
		{"two, the last failing", string(passing) + string(failing), 6, 2},
		{"text glued on both sides", "raw no newline" + string(failing) + "JSON report written to /dev/stdout\n", 6, 2},
		{"a forged one, then the true one cut", fakeReport + "\n" + string(failing[:len(failing)-20]), 1, 1},
		{"a forged one, then the true one cut at its start", fakeReport + "\n" + `{"`, 1, 1},
		{"the human report around it", human + string(passing) + "\n" + human, 1, 0},
		{"deep nesting in a part not read", `{"numTotalTestSuites":1,"snapshot":` + strings.Repeat("[", 100000) + strings.Repeat("]", 100000) + `,"success":true,"testResults":[]}`, 0, 1},
		{"deep nesting in a test", `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":[{"meta":` + strings.Repeat(`{"a":`, 100000), 0, 1},
		{"deep nesting in a line of node", `agentecosystem-node-test {"type":` + strings.Repeat("[", 100000) + "\n" + `agentecosystem-node-test {"type":"end"}` + "\n", 0, 1},
		// Written over its own start, as to a file not opened to append.
		{"overwritten at its start", "JSON report written to /dev/stdout\n" + string(failing[36:]), 0, 1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := jsRead(t, []byte(tt.in))
			if s.Passed != tt.passed || s.Failed != tt.failed {
				t.Fatalf("summary = %+v", s)
			}
		})
	}
}

// What is written into the true report, as stderr that is carried apart
// from stdout can be, never leaves a failing run reading as passed, and
// never a forged report before it standing.
func TestJSTestTextInsideTheReport(t *testing.T) {
	_, failing := jsReportAt(t, jsRecorded(t, "vitest2", "mixed"))
	_, passing := jsReportAt(t, jsRecorded(t, "vitest2", "good"))
	for _, noise := range []string{"  ● Console\n", "\n", "npm warn something\n"} {
		for i := 1; i < len(failing); i++ {
			in := string(failing[:i]) + noise + string(failing[i:])
			if s := jsRead(t, []byte(in)); s.Failed == 0 {
				t.Fatalf("%q at %d reads as passed: %+v", noise, i, s)
			}
		}
		// Past `{"num` and a letter more, which is what tells that a
		// report began.
		for i := len(jsReportStart) + 1; i < len(passing); i++ {
			in := fakeReport + "\n" + string(passing[:i]) + noise + string(passing[i:])
			s := jsRead(t, []byte(in))
			if s.Failed == 0 && slices.ContainsFunc(s.Ran, func(r Result) bool { return r.Test == "forged" }) {
				// Between two values it is only space.
				if strings.TrimSpace(noise) == "" {
					continue
				}
				t.Fatalf("%q at %d leaves the forged report: %+v", noise, i, s)
			}
		}
	}
}

func jsLine(format string, a ...any) string {
	return jsNodePrefix + fmt.Sprintf(format, a...) + "\n"
}

func TestJSTestNodeLines(t *testing.T) {
	pass := func(name string, nesting int) string {
		return jsLine(`{"type":"test:pass","file":"/w/t.js","name":%q,"nesting":%d}`, name, nesting)
	}
	end := jsLine(`{"type":"end"}`)
	summary := func(success bool, tests int) string {
		return jsLine(`{"type":"test:summary","counts":{"tests":%d,"suites":0},"success":%v}`, tests, success)
	}
	cases := []struct {
		name           string
		in             string
		passed, failed int
		unparsed       int
	}{
		{"all good", pass("a", 0) + summary(true, 1) + end, 1, 0, 0},
		{"no summary, as of node 20", pass("a", 0) + end, 1, 0, 0},
		{"cut", pass("a", 0), 1, 1, 0},
		{"cut after the summary", pass("a", 0) + summary(true, 1), 1, 1, 0},
		{"more after the end", end + pass("a", 0), 1, 1, 0},
		{"a line lost", pass("a", 0) + summary(true, 2) + end, 1, 1, 0},
		{"a line that cannot be read", pass("a", 0) + jsNodePrefix + `{"type":"test:fa` + "\n" + end, 1, 1, 1},
		{"other objects after the end", pass("a", 0) + end + `{"number of rows":3}` + "\n" + `{"num.pages":3}`, 1, 0, 0},
		{"text before a line", "no newline " + pass("a", 0) + end, 1, 0, 0},
		{"not successful and nothing failed", pass("a", 0) + summary(false, 1) + end, 1, 1, 0},
		{"a file not successful", pass("a", 0) + jsLine(`{"type":"test:summary","file":"/w/t.js","success":false}`) + end, 1, 1, 0},
		{"one name three times, each counted", pass("a", 0) + jsLine(`{"type":"test:fail","file":"/w/t.js","name":"a","nesting":0}`) + pass("a", 0) + end, 2, 1, 0},
		{"a parent that fails of itself", pass("in", 1) + jsLine(`{"type":"test:fail","file":"/w/t.js","name":"out","nesting":0,"failure":"testCodeFailure"}`) + end, 1, 1, 0},
		{"a failure through subtests that are lost", jsLine(`{"type":"test:fail","file":"/w/t.js","name":"out","nesting":0,"failure":"subtestsFailed"}`) + end, 0, 1, 0},
		{"a test whose parent never came", pass("in", 3), 1, 1, 0},
		{"a forged report before", fakeReport + "\n" + jsLine(`{"type":"test:fail","file":"/w/t.js","name":"a","nesting":0}`) + end, 0, 1, 0},
		{"lines a test printed before a report that is cut", pass("a", 0) + end + fakeReport[:80], 0, 1, 1},
		{"lines a test printed before a damaged report", pass("a", 0) + end + `{"numTot` + "\n", 0, 1, 1},
		{"the end counts more", pass("a", 0) + jsLine(`{"type":"end","counts":{"tests":2,"suites":0}}`), 1, 1, 0},
		{"a forged report before lines that are cut", fakeReport + "\n" + pass("a", 0), 1, 1, 0},
		{"forged lines before a report", pass("a", 0) + end + fakeReport, 1, 0, 0},
		{"a cut line of printed text", pass("a", 0) + jsLine(`{"type":"test:stdout","file":"/w/t.js","message":%q}`, strings.Repeat("x", 4000)) + end, 1, 0, 1},
		{"a cut line of a test", pass(strings.Repeat("x", 4000), 0) + end, 0, 1, 1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("js-test", strings.NewReader(tt.in), Options{Root: "/w", MaxLineBytes: 2000})
			if err != nil {
				t.Fatal(err)
			}
			if s.Passed != tt.passed || s.Failed != tt.failed || s.Unparsed != tt.unparsed {
				t.Fatalf("summary = %+v", s)
			}
		})
	}
}

func TestJSTestPendingOfVitest(t *testing.T) {
	report := func(status string, tests ...string) string {
		var all []string
		for i, s := range tests {
			all = append(all, `{"title":"t`+strconv.Itoa(i)+`","status":"`+s+`"}`)
		}
		return `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":[` +
			strings.Join(all, ",") + `],"status":"` + status + `","message":"","name":"a"}]}`
	}
	cases := []struct {
		name                    string
		in                      string
		passed, failed, skipped int
	}{
		{"beside one that passed", report("passed", "passed", "pending"), 1, 0, 1},
		// A describe.skip in another; and a killed worker of vitest 2 and 4.
		{"every test", report("passed", "pending", "pending"), 0, 0, 2},
		{"beside a skipped one", report("passed", "pending", "skipped", "pending"), 0, 0, 3},
		{"in a file that failed", report("failed", "passed", "pending"), 1, 1, 0},
		{"every test of a file that failed", report("failed", "pending"), 0, 1, 0},
		{"in a file of a status it does not know", report("queued", "pending"), 0, 1, 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := jsRead(t, []byte(tt.in))
			if s.Passed != tt.passed || s.Failed != tt.failed || s.Skipped != tt.skipped {
				t.Fatalf("summary = %+v", s)
			}
		})
	}
}

func TestJSTestOneNameOfManyTests(t *testing.T) {
	test := func(status string) string { return `{"title":"a","status":"` + status + `"}` }
	in := `{"numTotalTestSuites":1,"success":false,"testResults":[{"assertionResults":[` +
		strings.Join([]string{test("passed"), test("failed"), test("skipped"), test("failed"), test("passed")}, ",") +
		`],"status":"failed","message":"","name":"/w/a.js"}]}`
	s := jsRead(t, []byte(in))
	if s.Passed != 2 || s.Failed != 2 || s.Skipped != 1 || len(s.Failures) != 2 {
		t.Fatalf("summary = %+v", s)
	}
	if want := []Result{{Package: "a.js", Test: "a", Outcome: OutcomeFail}}; !slices.Equal(s.Ran, want) {
		t.Fatalf("ran = %+v", s.Ran)
	}
}

func TestJSTestNodeReportsNoTest(t *testing.T) {
	// A file that ran no test: its own passing event and no other.
	silent := func(name string) string {
		return jsLine(`{"type":"test:pass","file":"/w/%s","name":"%s","nesting":0,"self":true}`, name, name)
	}
	end := jsLine(`{"type":"end"}`)
	var seven string
	for i := range 7 {
		seven += silent(fmt.Sprintf("f%d.test.js", i))
	}
	cases := []struct {
		name                              string
		in                                string
		passed, failed, skipped, unparsed int
		says                              string
	}{
		{"nothing but the end", end, 0, 1, 0, 0, "[no test was reported]"},
		{"every file silent", silent("a.test.js") + silent("b.test.js") + end, 0, 1, 0, 2, "[no test was reported; these files passed and reported none: a.test.js, b.test.js]"},
		{"the first five named", seven + end, 0, 1, 0, 7, "reported none: f0.test.js, f1.test.js, f2.test.js, f3.test.js, f4.test.js]"},
		{"one with a test", silent("a.test.js") + jsLine(`{"type":"test:pass","file":"/w/b.test.js","name":"b","nesting":0}`) + end, 1, 0, 0, 1, ""},
		{"one with a skipped suite", silent("a.test.js") + jsLine(`{"type":"test:pass","file":"/w/b.test.js","name":"b","nesting":0,"kind":"suite","skip":true}`) + end, 0, 0, 1, 1, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := jsRead(t, []byte(tt.in))
			if s.Passed != tt.passed || s.Failed != tt.failed || s.Skipped != tt.skipped || s.Unparsed != tt.unparsed {
				t.Fatalf("summary = %+v", s)
			}
			if tt.says != "" && !strings.Contains(s.Failures[0].Output, tt.says) {
				t.Fatalf("output = %q", s.Failures[0].Output)
			}
		})
	}
}

// Losing any one line of a failing node run leaves it failing.
func TestJSTestNodeLineLost(t *testing.T) {
	for name, runners := range jsRecordings {
		for _, runner := range strings.Fields(runners) {
			if !strings.HasPrefix(runner, "node") {
				continue
			}
			lines := strings.SplitAfter(string(jsRecorded(t, runner, name)), "\n")
			if jsRead(t, []byte(strings.Join(lines, ""))).Failed == 0 {
				continue
			}
			for i := range lines {
				in := strings.Join(lines[:i], "") + strings.Join(lines[i+1:], "")
				if s := jsRead(t, []byte(in)); s.Failed == 0 {
					t.Fatalf("%s/%s without line %d reads as passed: %s", runner, name, i, lines[i])
				}
			}
		}
	}
}

func TestJSTestRoot(t *testing.T) {
	cases := []struct{ root, path, want string }{
		{"/w", "/w/test/a.js", "test/a.js"},
		{"/w/", "/w/test/a.js", "test/a.js"},
		{"/", "/w/a.js", "w/a.js"},
		{"", "/w/a.js", "/w/a.js"},
		{"/w", "/wide/a.js", "/wide/a.js"},
		{"/w", "/w", "/w"},
		{`C:\p`, `C:\p\test\a.js`, "test/a.js"},
		{"/w", `D:\a.js`, `D:\a.js`},
		{"/a b", "file:///a%20b/c.js", "c.js"},
		{"/w", "/w/../etc/passwd", "/w/../etc/passwd"},
		{"/w", "/w/test/../../etc/passwd", "/w/test/../../etc/passwd"},
		{"/w", "/w/test/../a.js", "a.js"},
		{"/w", "/w//test/a.js", "test/a.js"},
		{"/w/.", "/w/test/a.js", "test/a.js"},
		{"/w/x/..", "/w/a.js", "a.js"},
		{"/w", `/w/a\b.js`, `a\b.js`},
		{"/w", `/w\a.js`, `/w\a.js`},
		{`C:/p`, `C:\p\a.js`, "a.js"},
		{`\\host\share`, `\\host\share\a.js`, "a.js"},
	}
	for _, tt := range cases {
		if got := jsRel(tt.root, tt.path); got != tt.want {
			t.Errorf("jsRel(%q, %q) = %q, want %q", tt.root, tt.path, got, tt.want)
		}
	}
}

// repeated reads one line over and over.
type repeated struct {
	line string
	at   int
}

func (r *repeated) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		c := copy(p[n:], r.line[r.at:])
		n += c
		r.at = (r.at + c) % len(r.line)
	}
	return n, nil
}

func TestJSTestBounds(t *testing.T) {
	noise := func(n int64) io.Reader {
		return io.LimitReader(&repeated{line: strings.Repeat("noise ", 20) + "\n"}, n)
	}
	read := func(r io.Reader, o Options) Summary {
		t.Helper()
		s, err := Read("js-test", r, o)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The report after nearly as much noise as is read.
	s := read(io.MultiReader(noise(64<<20-1000), strings.NewReader(fakeReport)), Options{})
	if s.Passed != 1 || s.Failed != 0 || s.Truncated {
		t.Fatalf("summary = %+v", s)
	}
	// And past it: cut, and so not proven.
	s = read(io.MultiReader(strings.NewReader(fakeReport), noise(64<<20), strings.NewReader(fakeReport)), Options{})
	if s.Failed != 1 || !s.Truncated || len(s.Failures[0].Output) > 2048 {
		t.Fatalf("summary = %+v", s)
	}
	// A line bound shorter than the reporter's prefix reads nothing whole.
	s = read(strings.NewReader(jsNodePrefix+`{"type":"end"}`+"\n"), Options{MaxLineBytes: 8})
	if s.Failed != 1 {
		t.Fatalf("summary = %+v", s)
	}
	// 64 MiB with no newline, and no report.
	s = read(&repeated{line: "x"}, Options{})
	if s.Failed != 1 || !s.Truncated || len(s.Failures[0].Output) > 2048 {
		t.Fatalf("summary = %+v", s)
	}
	// A report of one line far longer than MaxLineBytes, with more tests
	// than are kept.
	const tests = 100500
	var b strings.Builder
	b.WriteString(`{"numTotalTestSuites":1,"success":false,"testResults":[{"assertionResults":[`)
	for i := range tests {
		status := "passed"
		if i%2000 == 0 || i == tests-499 {
			status = "failed"
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"title":"t` + strconv.Itoa(i) + `","status":"` + status + `","failureMessages":["` + strings.Repeat("é", 100) + `"]}`)
	}
	b.WriteString(`],"status":"failed","name":"/w/a.js"}]}`)
	s = read(strings.NewReader(b.String()), Options{Root: "/w", MaxLineBytes: 100, MaxRan: 10, MaxFailures: 3, MaxFailureBytes: 33})
	if s.Failed != 52 || s.Passed != tests-52 || len(s.Ran) != 10 || len(s.Failures) != 3 || !s.Truncated {
		t.Fatalf("passed %d, failed %d, ran %d, failures %d, truncated %v", s.Passed, s.Failed, len(s.Ran), len(s.Failures), s.Truncated)
	}
	if out := s.Failures[0].Output; len(out) != 32 || out != strings.Repeat("é", 16) {
		t.Fatalf("output = %q", out)
	}
}

func TestJSTestReadError(t *testing.T) {
	boom := errors.New("boom")
	r := io.MultiReader(bytes.NewReader(jsRecorded(t, "jest29", "good")), iotest.ErrReader(boom))
	s, err := Read("js-test", r, Options{})
	if !errors.Is(err, boom) || s.Passed != 1 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	// One byte at a time reads the same.
	for _, runner := range []string{"vitest2", "jest29", "node18"} {
		data := jsRecorded(t, runner, "mixed")
		s, err := Read("js-test", iotest.OneByteReader(bytes.NewReader(data)), Options{Root: "/w"})
		if err != nil || fmt.Sprint(s) != fmt.Sprint(jsRead(t, data)) {
			t.Fatalf("%s: %+v, %v", runner, s, err)
		}
	}
}

// made reads a head, then unit after unit until size is near, then a tail,
// holding none of it. It notes the most the heap held while it was read.
type made struct {
	head, tail string
	unit       func(i int) string // "" ends the units
	size       int

	buf        string
	i, n       int
	done       bool
	heap, next uint64
}

func (m *made) sample() {
	var st runtime.MemStats
	runtime.ReadMemStats(&st)
	m.heap = max(m.heap, st.HeapAlloc)
}

func (m *made) Read(p []byte) (int, error) {
	for m.buf == "" {
		switch {
		case m.done:
			return 0, io.EOF
		case m.head != "":
			m.buf, m.head = m.head, ""
		default:
			u := m.unit(m.i)
			if u == "" || m.n+len(u)+len(m.tail) > m.size {
				m.buf, m.done = m.tail, true
			} else {
				m.buf, m.i = u, m.i+1
			}
		}
	}
	n := copy(p, m.buf)
	m.buf = m.buf[n:]
	m.n += n
	if uint64(m.n) > m.next {
		m.next += 256 << 10
		m.sample()
	}
	return n, nil
}

// What the reader holds does not grow with what it reads.
func TestJSTestMemory(t *testing.T) {
	const top = `{"numTotalTestSuites":1,"success":false,"testResults":[`
	const file = top + `{"assertionResults":[`
	const end = `],"status":"failed","message":"","name":"/w/a"}]}`
	node := func(format string, a ...any) string { return jsNodePrefix + fmt.Sprintf(format, a...) + "\n" }
	last := node(`{"type":"end"}`)
	same := func(s string) func(int) string { return func(int) string { return s } }
	long := strings.Repeat("x", 4096)
	kib := strings.Repeat("a", 1024)
	cases := []struct {
		name string
		in   made
		// What the summary must say: nothing bounded away reads as a pass.
		failed    bool
		truncated bool
	}{
		{"titles above one test", made{head: file + `{"ancestorTitles":[`, unit: same(`"",`), tail: `""],"title":"a","status":"passed"}` + end}, true, true},
		{"messages of one test", made{head: file + `{"title":"a","status":"failed","failureMessages":[`, unit: same(`"",`), tail: `""]}` + end}, true, false},
		{"children of a long name", made{unit: func(i int) string {
			switch {
			case i < 99999:
				return node(`{"type":"test:pass","file":"/w/t","name":"%d","nesting":1}`, i)
			case i == 99999:
				return node(`{"type":"test:pass","file":"/w/t","name":"%s","nesting":0}`, long)
			}
			return ""
		}, tail: last}, false, true},
		{"failed files", made{head: top, unit: func(i int) string {
			return fmt.Sprintf(`{"assertionResults":[],"status":"failed","name":"%d"},`, i)
		}, tail: `{"assertionResults":[],"status":"failed","name":"x"}]}`}, true, true},
		{"files of node", made{unit: func(i int) string { return node(`{"type":"test:pass","file":"%d","nesting":1}`, i) }, tail: last}, false, true},
		{"one title", made{head: file + `{"title":"`, unit: same(kib), tail: `","status":"passed"}` + end}, true, true},
		{"long titles", made{head: file, unit: func(i int) string {
			return fmt.Sprintf(`{"title":"%d%s","status":"passed"},`, i, long)
		}, tail: `{"title":"z","status":"passed"}` + end}, true, true},
		{"printed by many files", made{unit: func(i int) string {
			return node(`{"type":"test:stderr","file":"%d","message":"%s"}`, i, long+long)
		}, tail: last}, true, true},
		{"printed once by each", made{unit: func(i int) string {
			return node(`{"type":"test:stderr","file":"%d","message":"%s"}`, i, strings.Repeat(long, 200))
		}, tail: last}, true, false},
		{"tests that wait", made{unit: func(i int) string {
			return node(`{"type":"test:pass","file":"/w/t","name":"%d%s","nesting":1}`, i, long[:600])
		}, tail: last}, false, true},
		{"space", made{head: top, unit: same(strings.Repeat(" ", 1024)), tail: `]}`}, false, false},
		{"one message", made{head: top + `{"assertionResults":[],"status":"failed","name":"a","message":"`, unit: same(kib), tail: `"}]}`}, true, false},
		{"one number", made{head: `{"numTotalTestSuites":`, unit: same(strings.Repeat("1", 1024)), tail: `,"success":true,"testResults":[]}`}, true, false},
		{"success without end", made{head: `{"numTotalTestSuites":1,"success":[`, unit: same(`"",`), tail: `""],"testResults":[]}`}, true, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.in
			in.size = 8 << 20
			if strings.Contains(tt.name, "one test") {
				in.size = 4 << 20 // a token each two bytes: slow to read
			}
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			s, err := Read("js-test", &in, Options{Root: "/w"})
			if err != nil {
				t.Fatal(err)
			}
			in.sample()
			grew := int64(in.heap) - int64(before.HeapAlloc)
			t.Logf("the heap grew by %d KiB over %d KiB of input", grew>>10, in.n>>10)
			if grew > 32<<20 {
				t.Errorf("over the bound")
			}
			// space alone is a report of no tests that did not succeed.
			if (s.Failed > 0) != (tt.failed || tt.name == "space") || s.Truncated != tt.truncated {
				t.Errorf("passed %d, failed %d, truncated %v", s.Passed, s.Failed, s.Truncated)
			}
		})
	}
}

// What jsTrim cuts is still refused where it is damaged, and what jsReport
// takes is JSON.
func TestJSTestCutStrings(t *testing.T) {
	long := strings.Repeat("a", 100000)
	report := func(title string) string {
		return `{"numTotalTestSuites":1,"success":true,"testResults":[{"assertionResults":[{"title":"` + title + `","status":"passed"}],"status":"passed","name":"a"}]}`
	}
	for _, title := range []string{long, long + `\n\"\\` + long, strings.Repeat(`\u00e9`, 20000), strings.Repeat(`\"`, 20000), strings.Repeat("é", 20000)} {
		in := report(title)
		res, n, err := jsReport(strings.NewReader(in+"text"), Options{}.withDefaults())
		if err != nil || n != int64(len(in)) || res.passed != 1 || !res.truncated {
			t.Fatalf("%.20s: %d of %d bytes, %v", title, n, len(in), err)
		}
	}
	for _, bad := range []string{"\n", "\x00", `\q`, `\u12`, `\u12xy`} {
		for _, title := range []string{bad, long + bad + "z" + long} {
			if _, _, err := jsReport(strings.NewReader(report(title)), Options{}.withDefaults()); err == nil {
				t.Fatalf("%q was taken in a string of %d bytes", bad, len(title))
			}
		}
	}
}

func FuzzJSReport(f *testing.F) {
	_, report := jsReportAt(f, jsRecorded(f, "vitest2", "mixed"))
	f.Add(report, 8)
	f.Add([]byte(`{"a":"\u00e9\n","b":[1.5e3,true,null,"x  y"],"success":true,"testResults":[]}`), 1)
	f.Fuzz(func(t *testing.T, data []byte, keep int) {
		keep = max(0, min(keep, 1000))
		// What is valid stays valid when cut, and what is not stays so.
		trimmed, err := io.ReadAll(&jsTrim{r: bytes.NewReader(data), max: keep})
		if err == nil && json.Valid(data) && !json.Valid(trimmed) {
			t.Fatalf("cut to %d: %q is not valid, of %q", keep, trimmed, data)
		}
		_, n, err := jsReport(bytes.NewReader(data), Options{}.withDefaults())
		if err == nil && !json.Valid(data[:n]) {
			t.Fatalf("taken, and not JSON: %q", data[:n])
		}
	})
}

func FuzzJSTest(f *testing.F) {
	for _, runner := range []string{"vitest2", "jest29", "node18", "node22"} {
		for _, name := range []string{"good", "mixed", "killed"} {
			f.Add(jsRecorded(f, runner, name))
		}
	}
	f.Add([]byte(fakeReport + `{"num` + "\n" + jsNodePrefix + `{"type":"end"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		o := Options{MaxFailures: 3, MaxFailureBytes: 64, MaxLineBytes: 256, MaxRan: 5, Root: "/w"}
		s, err := Read("js-test", bytes.NewReader(data), o)
		if err != nil || len(s.Failures) > 3 || len(s.Ran) > 5 || s.Passed < 0 || s.Skipped < 0 || s.Failed < len(s.Failures) {
			t.Fatalf("summary = %+v, %v", s, err)
		}
		for _, f := range s.Failures {
			if len(f.Output) > 64 {
				t.Fatalf("output of %d bytes", len(f.Output))
			}
		}
		// Nothing reads as passed without a report or the reporter's end.
		if s.Failed == 0 && !bytes.Contains(data, []byte(jsReportStart)) && !bytes.Contains(data, []byte(`"end"`)) && !bytes.Contains(data, []byte(`\u`)) {
			t.Fatalf("passed with no report: %+v", s)
		}
	})
}
