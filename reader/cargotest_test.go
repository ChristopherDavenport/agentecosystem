package reader

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func recordedCargo(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/cargotest-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func failureNames(s Summary) []string {
	var out []string
	for _, f := range s.Failures {
		out = append(out, f.Package+"|"+f.Test)
	}
	slices.Sort(out)
	return out
}

func ranNames(s Summary) []string {
	var out []string
	for _, r := range s.Ran {
		out = append(out, r.Package+"|"+r.Test+"|"+r.Outcome)
	}
	slices.Sort(out)
	return out
}

type cargoWant struct {
	passed, failed, skipped, unparsed int
	// failures and ran are compared sorted: the order of a binary's tests
	// is the order they happened to end in.
	failures  []string          // package|test
	ran       []string          // package|test|outcome
	outputHas map[string]string // by package|test
}

func checkCargo(t *testing.T, s Summary, want cargoWant) {
	t.Helper()
	if s.Passed != want.passed || s.Failed != want.failed || s.Skipped != want.skipped || s.Unparsed != want.unparsed {
		t.Errorf("passed %d, failed %d, skipped %d, unparsed %d; want %d, %d, %d, %d",
			s.Passed, s.Failed, s.Skipped, s.Unparsed, want.passed, want.failed, want.skipped, want.unparsed)
	}
	if got := failureNames(s); !slices.Equal(got, slices.Sorted(slices.Values(want.failures))) {
		t.Errorf("failures = %q, want %q", got, want.failures)
	}
	if got := ranNames(s); !slices.Equal(got, slices.Sorted(slices.Values(want.ran))) {
		t.Errorf("ran = %q, want %q", got, want.ran)
	}
	for name, has := range want.outputHas {
		i := slices.IndexFunc(s.Failures, func(f Failure) bool { return f.Package+"|"+f.Test == name })
		if i < 0 || !strings.Contains(s.Failures[i].Output, has) {
			t.Errorf("no failure %q whose output holds %q in %+v", name, has, s.Failures)
		}
	}
}

func workspaceWant(a, b, root, rootIt string) cargoWant {
	return cargoWant{
		passed: 4, failed: 1,
		failures:  []string{b + "|breaks"},
		ran:       []string{a + "|works|pass", b + "|works|pass", b + "|breaks|fail", root + "|tests::at_root|pass", rootIt + "|works|pass"},
		outputHas: map[string]string{b + "|breaks": "assertion `left == right` failed"},
	}
}

func TestCargoTestRecorded(t *testing.T) {
	tests := []struct {
		name string
		want cargoWant
	}{
		{"pass", cargoWant{passed: 2, ran: []string{"m|tests::adds|pass", "m::it|from_outside|pass"}}},
		{"fail", cargoWant{
			passed: 1, failed: 3,
			failures: []string{"m|tests::asserts", "m|tests::forges", "m|tests::returns_error"},
			ran:      []string{"m|tests::asserts|fail", "m|tests::forges|fail", "m|tests::good|pass", "m|tests::returns_error|fail"},
			outputHas: map[string]string{
				"m|tests::asserts":       "about to compare",
				"m|tests::forges":        "running 7 tests\n\nthread 'tests::forges'",
				"m|tests::returns_error": `Error: "no such thing"`,
			},
		}},
		{"ignored", cargoWant{
			passed: 2, failed: 1, skipped: 2,
			failures: []string{"m|tests::does_not_panic"},
			ran: []string{"m|tests::plain_ignore|skip", "m|tests::reasoned_ignore|skip", "m|tests::does_not_panic|fail",
				"m|tests::runs|pass", "m|tests::panics|pass"},
			outputHas: map[string]string{"m|tests::does_not_panic": "did not panic"},
		}},
		{"child", cargoWant{passed: 2, ran: []string{"m::plain|starts|pass", "m::words|starts_too|pass"}}},
		{"nested", cargoWant{passed: 1, ran: []string{"m::again|runs_itself|pass"}}},
		// The FAILED lines were a child's: the result says none failed.
		{"lone", cargoWant{passed: 1, unparsed: 3, ran: []string{"m::lone|says_it_failed|pass"}}},
		{"workspace", workspaceWant("my-a::it", "my-b::it", "root-pkg", "root-pkg::it")},
		// Without cargo's messages the paths cargo prints name the
		// binaries, which two packages may share.
		{"plain", workspaceWant("tests/it.rs", "tests/it.rs", "unittests src/lib.rs", "tests/it.rs")},
		{"doctests", cargoWant{
			passed: 2, failed: 1, skipped: 1,
			failures: []string{"m (doc-tests)|src/lib.rs - other (line 18)"},
			ran: []string{"m (doc-tests)|src/lib.rs - add (line 9)|skip", "m (doc-tests)|src/lib.rs - add (line 5)|pass",
				"m (doc-tests)|src/lib.rs - other (line 18)|fail", "m (doc-tests)|src/lib.rs - other (line 23) - compile fail|pass"},
			outputHas: map[string]string{"m (doc-tests)|src/lib.rs - other (line 18)": "doc output"},
		}},
		{"edition2024", cargoWant{
			passed: 3, failed: 1,
			failures: []string{"m (doc-tests)|src/lib.rs - one (line 5)"},
			ran: []string{"m (doc-tests)|src/lib.rs - one (line 1)|pass", "m (doc-tests)|src/lib.rs - one (line 5)|fail",
				"m (doc-tests)|src/lib.rs - two (line 16)|pass", "m (doc-tests)|src/lib.rs - one (line 9) - compile fail|pass"},
			outputHas: map[string]string{"m (doc-tests)|src/lib.rs - one (line 5)": "left: 1"},
		}},
		{"exit0", cargoWant{
			passed: 1, failed: 1,
			failures:  []string{"m|"},
			ran:       []string{"m::it|after|pass"},
			outputHas: map[string]string{"m|": "ended before it reported its result"},
		}},
		{"abort", cargoWant{
			passed: 1, failed: 1,
			failures:  []string{"m|"},
			ran:       []string{"m::it|after|pass"},
			outputHas: map[string]string{"m|": "SIGABRT"},
		}},
		{"harness", cargoWant{
			passed: 2, failed: 1,
			failures:  []string{"m::custom|"},
			ran:       []string{"m|tests::unit|pass", "m::later|later|pass"},
			outputHas: map[string]string{"m::custom|": "custom harness: 1 check failed"},
		}},
		{"compile", cargoWant{failed: 1, failures: []string{"p-a|"}, outputHas: map[string]string{"p-a|": "error[E0308]: mismatched types"}}},
		{"onethread", cargoWant{
			passed: 3, failed: 1,
			failures: []string{"m|tests::c_fails"},
			ran: []string{"m|tests::a_quiet|pass", "m|tests::b_chatty|pass", "m|tests::c_fails|fail",
				"m|tests::d_plain|pass"},
			outputHas: map[string]string{"m|tests::c_fails": "but is not"},
		}},
	}
	seen := map[string]bool{}
	for _, tt := range tests {
		seen[tt.name] = true
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(recordedCargo(t, tt.name)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkCargo(t, s, tt.want)
			if s.Truncated {
				t.Error("truncated")
			}
		})
	}
	for name := range cargoCases {
		if !seen[name] {
			t.Errorf("the recording %s is not tested", name)
		}
	}
}

// artifact is cargo's message for a built test binary.
func artifact(pkg, kind, name, exe string) string {
	return `{"reason":"compiler-artifact","package_id":"path+file:///w#` + pkg + `@0.1.0","target":{"kind":["` + kind + `"],"name":"` + name + `"},"executable":"/w/target/debug/deps/` + exe + `"}` + "\n"
}

const (
	builtTwo = `{"reason":"build-finished","success":true}` + "\n"
	headerA  = "     Running unittests src/lib.rs (target/debug/deps/a-1111)\n"
	headerB  = "     Running tests/b.rs (target/debug/deps/b-2222)\n"
	passA    = "\nrunning 1 test\ntest one ... ok\n\ntest result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n\n"
	failB    = "\nrunning 1 test\ntest two ... FAILED\n\nfailures:\n\n---- two stdout ----\nboom\n\nfailures:\n    two\n\ntest result: FAILED. 0 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n\n"
	errorB   = "error: test failed, to rerun pass `-p pkg --test b`\n"
)

func TestCargoTestByHand(t *testing.T) {
	messages := artifact("pkg", "lib", "a", "a-1111") + artifact("pkg", "test", "b", "b-2222") + builtTwo
	both := cargoWant{
		passed: 1, failed: 1,
		failures: []string{"pkg::b|two"},
		ran:      []string{"pkg|one|pass", "pkg::b|two|fail"},
	}
	result := func(status string, passed, failed, ignored string) string {
		return "test result: " + status + ". " + passed + " passed; " + failed + " failed; " + ignored + " ignored; 0 measured; 0 filtered out;\n"
	}
	tests := []struct {
		name string
		in   string
		want cargoWant
	}{
		{"in order", messages + headerA + passA + headerB + failB + errorB, both},
		// The header of the second binary comes before the first is done.
		{"a header early", messages + headerA + "\nrunning 1 test\n" + headerB + "test one ... ok\n\n" + result("ok", "1", "0", "0") + failB + errorB, both},
		// The headers come after their blocks have begun.
		{"a header late", messages + "\nrunning 1 test\ntest one ... ok\n" + headerA + result("ok", "1", "0", "0") + "\nrunning 1 test\n" + headerB + "test two ... FAILED\nfailures:\n\nfailures:\n    two\n" + result("FAILED", "0", "1", "0") + errorB, both},
		// The error line comes before the lines of the binary it is about.
		{"the error early", messages + headerA + passA + headerB + "\nrunning 1 test\n" + errorB + "test two ... FAILED\nfailures:\n\nfailures:\n    two\n" + result("FAILED", "0", "1", "0"),
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg::b|two"}, ran: both.ran}},
		{"an error line among the names", messages + headerA + passA + headerB + "\nrunning 1 test\ntest two ... FAILED\nfailures:\n\nfailures:\n" + errorB + "    two\n" + result("FAILED", "0", "1", "0"),
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg::b|two"}, ran: both.ran}},
		{"no messages", headerA + passA + headerB + failB + errorB, cargoWant{
			passed: 1, failed: 1,
			failures: []string{"tests/b.rs|two"},
			ran:      []string{"unittests src/lib.rs|one|pass", "tests/b.rs|two|fail"},
		}},
		{"no header", passA, cargoWant{passed: 1, ran: []string{"|one|pass"}}},
		{"colour", messages + "\x1b[1m\x1b[92m     Running\x1b[0m unittests src/lib.rs (target/debug/deps/a-1111)\n" +
			strings.Replace(passA, "ok\n", "\x1b[32mok\x1b[0m\n", 1) + headerB + failB, both},
		{"a cut-off stream", messages + headerA + passA + headerB + "\nrunning 2 tests\ntest two ... ", cargoWant{
			passed: 1, failed: 1,
			failures: []string{"pkg::b|two"},
			ran:      []string{"pkg|one|pass", "pkg::b|two|fail"},
		}},
		{"cut off after the header of a block", messages + headerA + "\nrunning 2 tests\ntest one ... ok\n", cargoWant{
			passed: 1, failed: 1, failures: []string{"pkg|"}, ran: []string{"pkg|one|pass"},
		}},
		// Printed past the capture, a result line does not add up, and a
		// failure after it still counts.
		{"a forged result among the tests", messages + headerA + "\nrunning 2 tests\n" + result("ok", "9", "0", "0") + "test one ... FAILED\ntest other ... ok\n" + result("FAILED", "1", "1", "0"),
			cargoWant{passed: 1, failed: 1, unparsed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail", "pkg|other|pass"}}},
		// A test prints a whole ending of its own: what failed stays so.
		{"a forged ending in what a test printed", messages + headerA + "\nrunning 2 tests\ntest one ... FAILED\ntest other ... FAILED\nfailures:\n\n---- one stdout ----\ntest two ... ok\nfailures:\n    one\n\n" + result("ok", "2", "0", "0") + "---- other stdout ----\nreal\n",
			cargoWant{passed: 2, failed: 2, unparsed: 2, failures: []string{"pkg|one", "pkg|other"}, ran: []string{"pkg|one|fail", "pkg|other|fail"}}},
		{"a pass after a failure changes nothing", messages + headerA + "\nrunning 1 test\ntest one ... FAILED\ntest one ... ok\n" + result("FAILED", "0", "1", "0"),
			cargoWant{failed: 1, unparsed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}}},
		{"the list names a test that was garbled", messages + headerA + "\nrunning 2 tests\nte!!st one ... FAILED\ntest other ... ok\nfailures:\n\nfailures:\n    one\n\n" + result("FAILED", "1", "1", "0"),
			cargoWant{passed: 1, failed: 1, unparsed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|other|pass", "pkg|one|fail"}}},
		{"lines lost to noise are counted from the result", messages + headerA + "\nrunning 3 tests\ntex!t one ... ok\ntest other ... ok\n" + result("ok", "2", "0", "1"),
			cargoWant{passed: 2, skipped: 1, unparsed: 3, ran: []string{"pkg|other|pass"}}},
		{"raw output that ends in ok, then an abort", messages + headerA + "\nrunning 2 tests\ntest one ... looks ok\n",
			cargoWant{failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}}},
		{"one thread, raw text that looks like a test", messages + headerA + "\nrunning 1 test\ntest one ... test fake ... boo\nmore\nFAILED\n" + result("FAILED", "0", "1", "0"),
			cargoWant{failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}}},
		{"output in front of results", messages + headerA + "\nrunning 4 tests\nhellotest one ... ok\nlatest test test two ... FAILED\n$ test three - should panic ... ok\ntest output: test four ... ignored, needs ... a network\n" + result("FAILED", "2", "1", "1"),
			cargoWant{passed: 2, failed: 1, skipped: 1, failures: []string{"pkg|two"}, ran: []string{"pkg|one|pass", "pkg|two|fail", "pkg|three|pass", "pkg|four|skip"}}},
		{"output in front of a doc test", messages + "   Doc-tests a\n\nrunning 2 tests\nxtest src/lib.rs - test (line 3) ... ok\ntest src/lib.rs - f (line 9) ... ok\n" + result("ok", "2", "0", "0"),
			cargoWant{passed: 2, ran: []string{"pkg (doc-tests)|src/lib.rs - test (line 3)|pass", "pkg (doc-tests)|src/lib.rs - f (line 9)|pass"}}},
		{"a result in front of which the name is known", messages + headerA + "\nrunning 1 test\ntest one ... FAILED\nsaid test one ... ok\n" + result("FAILED", "0", "1", "0"),
			cargoWant{failed: 1, unparsed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}}},
		{"an open test comes first", messages + headerA + "\nrunning 1 test\ntest one ... said\nxtest two ... ok\n" + result("ok", "1", "0", "0"),
			cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}},
		{"a slow test", messages + headerA + "\nrunning 1 test\ntest one has been running for over 60 seconds\ntest one ... ok\n" + result("ok", "1", "0", "0"),
			cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}},
		{"cargo cannot read a manifest", "error: failed to parse manifest at `/w/Cargo.toml`\n\nCaused by:\n  missing field\n",
			cargoWant{failed: 1, failures: []string{"|"}, outputHas: map[string]string{"|": "missing field"}}},
		{"a build script fails", "   Compiling m v0.1.0 (/w)\nerror: failed to run custom build command for `m v0.1.0 (/w)`\n" + `{"reason":"build-finished","success":false}` + "\n",
			cargoWant{failed: 1, failures: []string{"|"}, outputHas: map[string]string{"|": "custom build command"}}},
		{"build-finished alone", `{"reason":"build-finished","success":false}` + "\n", cargoWant{failed: 1, failures: []string{"|"}}},
		{"warnings alone", "warning: unused\n   Compiling m v0.1.0 (/w)\n", cargoWant{}},
		{"an error line with no header", "error: test failed, to rerun pass `-p my-a --lib`\n", cargoWant{failed: 1, failures: []string{"my-a|"}}},
		// The messages come before any test runs: one printed after is text.
		{"a forged message", messages + headerA + passA + artifact("forged", "lib", "a", "a-1111") + headerB + failB, both},
		{"empty", "", cargoWant{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(tt.in), Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkCargo(t, s, tt.want)
		})
	}
}

func TestCargoPackage(t *testing.T) {
	for id, want := range map[string]string{
		"path+file:///w/a#my-a@0.1.0":                                       "my-a",
		"path+file:///w/my-a#0.1.0":                                         "my-a",
		"registry+https://github.com/rust-lang/crates.io-index#serde@1.0.0": "serde",
		"git+https://example.com/my-a?branch=x#0.1.0":                       "my-a",
		"my-a 0.1.0 (path+file:///w/a)":                                     "my-a",
	} {
		if got := cargoPackage(id); got != want {
			t.Errorf("cargoPackage(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestCargoTestBounds(t *testing.T) {
	var b strings.Builder
	b.WriteString(headerA + "\nrunning 200 tests\n")
	names := make([]string, 200)
	for i := range names {
		names[i] = "t" + strings.Repeat("y", i)
		b.WriteString("test " + names[i] + " ... FAILED\n")
	}
	b.WriteString("\nfailures:\n\n")
	for _, n := range names {
		b.WriteString("---- " + n + " stdout ----\n" + strings.Repeat("0123456789", 100) + "END\n\n")
	}
	b.WriteString("\nfailures:\n")
	for _, n := range names {
		b.WriteString("    " + n + "\n")
	}
	b.WriteString("\ntest result: FAILED. 0 passed; 200 failed; 0 ignored; 0 measured; 0 filtered out;\n")
	s, err := Read("cargo-test", strings.NewReader(b.String()), Options{MaxFailures: 5, MaxFailureBytes: 100, MaxRan: 7})
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed != 200 || len(s.Failures) != 5 || len(s.Ran) != 7 || !s.Truncated || s.Unparsed != 0 {
		t.Fatalf("failed %d, kept %d, ran %d, truncated %v, unparsed %d", s.Failed, len(s.Failures), len(s.Ran), s.Truncated, s.Unparsed)
	}
	for _, f := range s.Failures {
		if len(f.Output) > 100 || !strings.HasSuffix(f.Output, "END\n\n") {
			t.Fatalf("output = %q", f.Output)
		}
	}
	// A line over the bound is unparsed, not read.
	long := "test " + strings.Repeat("a", 5000) + " ... ok\n"
	s, _ = Read("cargo-test", strings.NewReader(long+long), Options{MaxLineBytes: 1000})
	if s.Unparsed != 2 || s.Passed != 0 {
		t.Fatalf("summary = %+v", s)
	}
	// The input bound.
	s, _ = Read("cargo-test", strings.NewReader(recordedCargo(t, "pass")+strings.Repeat("x\n", 10000)), Options{MaxInputBytes: 2000})
	if !s.Truncated {
		t.Fatalf("summary = %+v", s)
	}
}

func TestCargoTestReadErrorKeepsWhatWasRead(t *testing.T) {
	boom := errors.New("boom")
	r := io.MultiReader(strings.NewReader(recordedCargo(t, "pass")), iotest.ErrReader(boom))
	s, err := Read("cargo-test", r, Options{})
	if !errors.Is(err, boom) || s.Passed != 2 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
}

func FuzzCargoTest(f *testing.F) {
	for name := range cargoCases {
		f.Add([]byte(recordedCargo(f, name)))
	}
	for _, name := range []string{"split-name", "split-result", "split-newline"} {
		f.Add([]byte(recordedCargo(f, name)))
	}
	f.Add([]byte(artifact("p", "lib", "a", "a-1111") + "{\"reason\":\"x\",   Compiling y\n\"z\":1}\n" + builtTwo +
		"running 1 test\ntest a ... " + headerA + "ok\nerror: test failed, to rerun pass `--lib`\n\nCaused by:\n"))
	f.Add([]byte(artifact("p", "lib", "a", "a-1111") + builtTwo + "runni    Finished `test` profile [x] target(s) in 0.35s\n" +
		"ng 1 testwarning: `p` (lib) generated 1 warning\n\ntest a ... ok\n"))
	f.Add([]byte(headerA + "running 2 tests\ntest a ... x\nok\nfailures:\n---- a stdout ----\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		o := Options{MaxFailures: 3, MaxFailureBytes: 64, MaxLineBytes: 256, MaxRan: 4}
		s, _ := Read("cargo-test", bytes.NewReader(data), o)
		if len(s.Failures) > 3 || len(s.Ran) > 4 || s.Passed < 0 || s.Skipped < 0 || s.Failed < len(s.Failures) {
			t.Fatalf("summary = %+v", s)
		}
		for _, f := range s.Failures {
			if len(f.Output) > 64 {
				t.Fatalf("output of %d bytes", len(f.Output))
			}
		}
	})
}

// Cargo's headers go to stderr and libtest's lines to stdout, so a header
// can overtake the lines of the binary before it.
func TestCargoTestNamesBlocksAtTheEnd(t *testing.T) {
	const (
		headerC = "     Running tests/c.rs (target/debug/deps/c-3333)\n"
		headerH = "     Running tests/custom.rs (target/debug/deps/custom-4444)\n"
		docs    = "   Doc-tests a\n"
		okEnd   = "; 0 ignored; 0 measured; 0 filtered out;\n\n"
	)
	messages := artifact("pkg", "lib", "a", "a-1111") + artifact("pkg", "test", "b", "b-2222") +
		artifact("pkg", "test", "c", "c-3333") + artifact("pkg", "test", "custom", "custom-4444") + builtTwo
	block := func(tests ...string) string {
		out := "\nrunning " + strconv.Itoa(len(tests)) + " tests\n"
		for _, name := range tests {
			out += "test " + name + " ... ok\n"
		}
		return out + "\ntest result: ok. " + strconv.Itoa(len(tests)) + " passed; 0 failed" + okEnd
	}
	const doc = "src/lib.rs - f (line 3)"
	three := []string{"pkg|one|pass", "pkg::b|two|pass", "pkg::c|three|pass"}
	tests := []struct {
		name string
		in   string
		want cargoWant
	}{
		{"one header early", headerA + headerB + block("one") + block("two"),
			cargoWant{passed: 2, ran: three[:2]}},
		{"three headers early", headerA + headerB + headerC + block("one") + block("two") + block("three"),
			cargoWant{passed: 3, ran: three}},
		{"each a binary early", headerA + headerB + block("one") + headerC + block("two") + block("three"),
			cargoWant{passed: 3, ran: three}},
		{"the failure and its error line", headerA + "error: test failed, to rerun pass `--lib`\n" + headerB + failB + block("two"),
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg|two"}, ran: []string{"pkg|two|fail", "pkg::b|two|pass"}}},
		{"an empty block ahead", headerA + headerB + block() + block("two"),
			cargoWant{passed: 1, ran: three[1:2]}},
		{"doc tests after", headerA + headerB + docs + block("one") + block("two") + block(doc),
			cargoWant{passed: 3, ran: []string{three[0], three[1], "pkg (doc-tests)|" + doc + "|pass"}}},
		{"the doc tests' header first", headerA + docs + block("one") + block(),
			cargoWant{passed: 1, ran: three[:1]}},
		{"empty binaries and empty doc tests", headerA + headerB + docs + block() + block("two") + block(),
			cargoWant{passed: 1, ran: three[1:2]}},
		// With a binary that prints no block the counts differ, and each
		// block keeps the header it had.
		{"a harness of its own", headerH + headerA + block("one") + headerB + block("two"),
			cargoWant{passed: 2, ran: three[:2]}},
		{"a harness of its own, and doc tests", headerH + headerA + block("one") + headerB + block("two") + docs + block(doc),
			cargoWant{passed: 3, ran: []string{three[0], three[1], "pkg (doc-tests)|" + doc + "|pass"}}},
		{"a harness of its own, and empty doc tests", headerA + block("one") + headerH + headerB + block("two") + docs + block(),
			cargoWant{passed: 2, ran: three[:2]}},
		// Two blocks of one library's doc tests, merged and not.
		{"two blocks of doc tests", headerA + block() + docs + block(doc) + block("src/lib.rs - g (line 9) - compile fail"),
			cargoWant{passed: 2, ran: []string{"pkg (doc-tests)|" + doc + "|pass", "pkg (doc-tests)|src/lib.rs - g (line 9) - compile fail|pass"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(messages+tt.in), Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkCargo(t, s, tt.want)
		})
	}
}

func TestCargoTestPastTheBoundOfBlocksLosesNothing(t *testing.T) {
	one := headerA + "\nrunning 0 tests\ntest result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out;\n"
	in := strings.Repeat(one, maxCargoBlocks+10) + headerB + failB + errorB
	s, err := Read("cargo-test", strings.NewReader(in), Options{})
	if err != nil {
		t.Fatal(err)
	}
	checkCargo(t, s, cargoWant{failed: 1, failures: []string{"tests/b.rs|two"}, ran: []string{"tests/b.rs|two|fail"}})
	if s.Truncated {
		t.Error("truncated")
	}
}

func TestIsDocTestName(t *testing.T) {
	for name, want := range map[string]bool{
		"src/lib.rs - add (line 5)": true, "src/lib.rs - (line 3)": true,
		"src/lib.rs - f (line 23) - compile fail": true, "src/lib.rs - f (line 2) - compile": true,
		"tests::adds": false, "works": false, "a (line 3)": false, "a - b (line )": false, "a - b (line x)": false, "": false,
	} {
		if got := isDocTestName(name); got != want {
			t.Errorf("isDocTestName(%q) = %v", name, got)
		}
	}
}

func TestGluedResultCostsTheLengthOfTheLine(t *testing.T) {
	for _, line := range []string{
		strings.Repeat("test ", 200000) + "x ... ok",
		strings.Repeat("test a - ", 100000) + "(line 1) ... ok",
		strings.Repeat(" - ", 300000) + "(line 1) ... ok",
		strings.Repeat(" ... ignored, ", 100000),
	} {
		start := time.Now()
		for range 10 {
			gluedResult(line)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%.40q took %v", line, d)
		}
	}
}

func TestCargoTestRunsAndLinesATestPrinted(t *testing.T) {
	messages := artifact("pkg", "lib", "a", "a-1111") + artifact("pkg", "test", "b", "b-2222") + builtTwo
	result := func(passed, failed int) string {
		status := "ok"
		if failed > 0 {
			status = "FAILED"
		}
		return fmt.Sprintf("test result: %s. %d passed; %d failed; 0 ignored; 0 measured; 0 filtered out;\n", status, passed, failed)
	}
	const ended = "pkg|"
	early := cargoWant{failed: 1, failures: []string{ended}}
	child := "\nrunning 1 test\ntest inner ... FAILED\nfailures:\n\nfailures:\n    inner\n\n" + result(0, 1)
	tests := []struct {
		name string
		in   string
		want cargoWant
	}{
		{"a child's run", headerA + "\nrunning 1 test\n" + child + "test one ... ok\n" + result(1, 0),
			cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}},
		{"a child's run in an open test", headerA + "\nrunning 1 test\ntest one ... \n" + child + "ok\n" + result(1, 0),
			cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}},
		{"runs inside runs", headerA + "\nrunning 1 test\n\nrunning 2 tests\n\nrunning 0 tests\n" + result(0, 0) + result(2, 0) + "test one ... ok\n" + result(1, 0),
			cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}},
		// Whatever comes of a run being read past, a binary with no result
		// of its own ended early.
		{"the output ends in one", headerA + "\nrunning 1 test\n\nrunning 1 test\ntest inner ... ok\n", early},
		{"the next header comes in one", headerA + "\nrunning 1 test\n\nrunning 1 test\n" + headerB + "test two ... ok\n" + result(1, 0), early},
		// The binaries after one are still counted.
		{"a header in a run that never ends", headerA + "\nrunning 1 test\n\nrunning 5 tests\n" + headerB + "\nrunning 1 test\ntest two ... ok\n" + result(1, 0),
			cargoWant{passed: 1, failed: 1, failures: []string{ended}, ran: []string{"pkg::b|two|pass"}}},
		{"cargo's error line, then the next binary before its header", headerA + "\nrunning 1 test\nerror: test failed, to rerun pass `--lib`\n\nrunning 1 test\n" + headerB + "test two ... ok\n" + result(1, 0),
			cargoWant{passed: 1, failed: 1, failures: []string{ended}, ran: []string{"pkg::b|two|pass"}}},
		// The process exits, and the next binary's header is late: its run
		// is read as one the test started.
		{"an exit and a late header", headerA + "\nrunning 1 test\n\nrunning 1 test\ntest two ... ok\n" + result(1, 0) + headerB, early},
		{"an exit and two late headers", headerA + "\nrunning 1 test\n\nrunning 1 test\ntest two ... ok\n" + result(1, 0) + "\nrunning 1 test\ntest three ... ok\n" + result(1, 0), early},
		{"an exit, a late header and the doc tests", headerA + "\nrunning 1 test\n\nrunning 1 test\ntest two ... ok\n" + result(1, 0) + headerB + "   Doc-tests a\n\nrunning 0 tests\n" + result(0, 0), early},
		{"more runs than are followed", headerA + "\nrunning 1 test\n" + strings.Repeat("running 1 test\n", maxNestedRuns+1) + strings.Repeat(result(1, 0), maxNestedRuns+2), cargoWant{failed: 1, unparsed: 2, failures: []string{ended}}},
		// A FAILED line a test printed.
		{"a lone failure", headerA + "\nrunning 1 test\ntest one ... FAILED\ntest other ... FAILED\ntest one ... ok\n" + result(1, 0),
			cargoWant{passed: 1, unparsed: 3, ran: []string{"pkg|one|pass"}}},
		{"a failure printed after a pass", headerA + "\nrunning 2 tests\ntest one ... ok\ntest two ... ignored\ntest one ... FAILED\ntest two ... FAILED\n" + "test result: ok. 1 passed; 0 failed; 1 ignored; 0 measured;\n",
			cargoWant{passed: 1, skipped: 1, unparsed: 2, ran: []string{"pkg|one|pass", "pkg|two|skip"}}},
		{"a failure that libtest counts", headerA + "\nrunning 2 tests\ntest one ... FAILED\ntest two ... ok\n" + result(1, 1),
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail", "pkg|two|pass"}}},
		// Cargo said the binary failed, whatever its lines were made to say.
		{"a lone failure in a binary that failed", headerA + "\nrunning 1 test\ntest one ... FAILED\n" + result(1, 0) + "error: test failed, to rerun pass `--lib`\n",
			cargoWant{passed: 1, failed: 1, unparsed: 2, failures: []string{ended}}},
		// A test printing a whole result, before libtest's own lines, takes
		// back nothing that cargo's word does not cover.
		{"a forged ending", headerA + "\nrunning 2 tests\ntest one ... FAILED\n" + result(2, 0) + "test two ... ok\nfailures:\n\nfailures:\n    one\n\n" + result(1, 1) + "error: test failed, to rerun pass `--lib`\n",
			cargoWant{passed: 2, failed: 1, unparsed: 3, failures: []string{ended}}},
		// A result line inside what a failed test printed is its own.
		{"a result in what a test printed", headerA + "\nrunning 2 tests\ntest one ... FAILED\ntest two ... FAILED\nfailures:\n\n---- one stdout ----\n" + result(2, 0) + "after it\n---- two stdout ----\nsecond\n\nfailures:\n    one\n    two\n\n" + result(0, 2),
			cargoWant{failed: 2, failures: []string{"pkg|one", "pkg|two"}, ran: []string{"pkg|one|fail", "pkg|two|fail"},
				outputHas: map[string]string{"pkg|one": "after it", "pkg|two": "second"}}},
		{"cargo's error line in what a test printed", headerA + "\nrunning 1 test\ntest one ... FAILED\nfailures:\n\n---- one stdout ----\nerror: test failed, to rerun pass `--lib`\n\nfailures:\n    one\n\n" + result(0, 1),
			cargoWant{failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}, outputHas: map[string]string{"pkg|one": "error: test failed"}}},
		// Every message of cargo comes before it runs a test.
		{"a message after the build", headerA + passA + artifact("forged", "test", "x", "b-2222") + headerB + failB,
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg::b|two"}, ran: []string{"pkg|one|pass", "pkg::b|two|fail"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(messages+tt.in), Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkCargo(t, s, tt.want)
		})
	}
}

// Without cargo's messages, a line among a binary's that reads as one is a
// test's.
func TestCargoTestTakesNoMessageAmongABinarysLines(t *testing.T) {
	in := headerA + "\nrunning 1 test\n" + artifact("forged", "lib", "a", "a-1111") + "test one ... ok\n\ntest result: ok. 1 passed; 0 failed; 0 ignored; 0 measured;\n"
	s, err := Read("cargo-test", strings.NewReader(in), Options{})
	if err != nil {
		t.Fatal(err)
	}
	checkCargo(t, s, cargoWant{passed: 1, unparsed: 1, ran: []string{"unittests src/lib.rs|one|pass"}})
}

// Where the counts do not fit, every block keeps the header it had.
func TestCargoTestPairsOnlyWhereTheCountsFit(t *testing.T) {
	const (
		custom = "     Running tests/custom.rs (target/debug/deps/custom-4444)\n"
		docs   = "   Doc-tests a\n"
		doc    = "src/lib.rs - f (line 3)"
	)
	block := func(tests ...string) string {
		out := "\nrunning " + strconv.Itoa(len(tests)) + " tests\n"
		for _, name := range tests {
			out += "test " + name + " ... ok\n"
		}
		return out + "\ntest result: ok. " + strconv.Itoa(len(tests)) + " passed; 0 failed; 0 ignored; 0 measured;\n\n"
	}
	lib := func(edition string) string {
		return `{"reason":"compiler-artifact","package_id":"path+file:///w#pkg@0.1.0","target":{"kind":["lib"],"name":"a","edition":"` + edition + `"},"executable":"/w/target/debug/deps/a-1111"}` + "\n"
	}
	others := artifact("pkg", "test", "b", "b-2222") + artifact("pkg", "test", "custom", "custom-4444") + builtTwo
	// A harness that prints no block, and a library with two blocks of doc
	// tests, the first empty, add up to one block a header.
	mixed := custom + headerA + block("one") + docs + block() + block(doc)
	tests := []struct {
		name string
		in   string
		ran  []string
	}{
		{"merged doc tests can have two blocks", lib("2024") + others + mixed,
			[]string{"pkg|one|pass", "pkg (doc-tests)|" + doc + "|pass"}},
		// Before 2024 they cannot, and the counts are taken to fit.
		{"doc tests that are not merged", lib("2021") + others + mixed,
			[]string{"pkg::custom|one|pass", "pkg (doc-tests)|" + doc + "|pass"}},
		{"more blocks than headers", lib("2021") + others + headerA + headerB + custom + block("one") + block("two") + block("three") + block("four"),
			[]string{"pkg::custom|one|pass", "pkg::custom|two|pass", "pkg::custom|three|pass", "pkg::custom|four|pass"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(tt.in), Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkCargo(t, s, cargoWant{passed: len(tt.ran), ran: tt.ran})
		})
	}
}
