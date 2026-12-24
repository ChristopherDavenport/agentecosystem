package reader

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Runs of 40 test binaries in containers, cut to the binaries around a
// header that landed inside a line: in the middle of a test's line, of the
// result line, and before the newline of a test's line.
func TestCargoTestSplitRecorded(t *testing.T) {
	for name, binaries := range map[string][]int{
		"split-name":    {16, 17, 18},
		"split-result":  {37, 38, 39},
		"split-newline": {3, 4, 5},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Read("cargo-test", strings.NewReader(recordedCargo(t, name)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := cargoWant{passed: len(binaries)}
			for _, b := range binaries {
				want.ran = append(want.ran, fmt.Sprintf("r::t%02d|t%02d_a|pass", b, b))
			}
			checkCargo(t, s, want)
		})
	}
}

func TestCargoTestSplitLines(t *testing.T) {
	const (
		headerC = "     Running tests/c.rs (target/debug/deps/c-3333)\n"
		docs    = "   Doc-tests a\n"
		unknown = "     Running tests/x.rs (target/debug/deps/x-9999)"
		passed  = "test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n"
		start   = "\nrunning 1 test\n"
	)
	messages := artifact("pkg", "lib", "a", "a-1111") + artifact("pkg", "test", "b", "b-2222") + artifact("pkg", "test", "c", "c-3333") + builtTwo
	one := []string{"pkg|one|pass"}
	two := []string{"pkg|one|pass", "pkg::b|two|pass"}
	both := cargoWant{passed: 2, ran: two}
	// second is the run of tests/b.rs.
	second := start + "test two ... ok\n\n" + passed
	failing := func(printed, name string) string {
		return "\nrunning 1 test\ntest one ... FAILED\n\nfailures:\n\n---- one stdout ----\n" + printed + "\n\nfailures:\n" + name +
			"\ntest result: FAILED. 0 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out;\n"
	}
	failed := func(has string) cargoWant {
		return cargoWant{failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail"}, outputHas: map[string]string{"pkg|one": has}}
	}
	tests := []struct {
		name string
		in   string
		want cargoWant
	}{
		{"in the word running", headerA + "\nrunning 1 te" + headerB + "st\ntest one ... ok\n\n" + passed + second, both},
		{"in the word test", headerA + start + "te" + headerB + "st one ... ok\n\n" + passed + second, both},
		{"in a name", headerA + start + "test on" + headerB + "e ... ok\n\n" + passed + second, both},
		{"before the dots", headerA + start + "test one" + headerB + " ... ok\n\n" + passed + second, both},
		{"before the result word", headerA + start + "test one ... " + headerB + "ok\n\n" + passed + second, both},
		{"in the result word", headerA + start + "test one ... o" + headerB + "k\n\n" + passed + second, both},
		{"before a newline", headerA + start + "test one ... ok" + headerB + "\n\n" + passed + second, both},
		{"in the counts", headerA + start + "test one ... ok\n\ntest result: ok. 1 pas" + headerB + "sed; 0 failed; 0 ignored; 0 measured;\n" + second, both},
		{"after the counts", headerA + start + "test one ... ok\n\n" + strings.TrimSuffix(passed, "; finished in 0.00s\n") + headerB + "; finished in 0.00s\n" + second, both},
		{"a line cut twice", headerA + start + "test o" + headerB + "ne ..." + headerC + " ok\n\n" + passed + second + start + "test three ... ok\n\n" + passed,
			cargoWant{passed: 3, ran: []string{two[0], two[1], "pkg::c|three|pass"}}},
		{"two headers in a row", headerA + start + "test one ... " + headerB + headerC + "ok\n\n" + passed + second + start + "test three ... ok\n\n" + passed,
			cargoWant{passed: 3, ran: []string{two[0], two[1], "pkg::c|three|pass"}}},
		{"text before a header, then a binary that starts", headerA + "\nrunning 1 test\ntest one ... ok\n" + "\nP" + headerB + "running 1 test\ntest two ... ok\n\n" + passed,
			cargoWant{passed: 2, failed: 1, unparsed: 1, failures: []string{"pkg|"}, ran: two}},
		{"a doc test's name among a binary's", headerA + start + "test src/lib.rs - f (line 3) ... ok\ntest one ... ok\n\n" + passed + docs + start + "test src/lib.rs - g (line 9) ... ok\n\n" + passed,
			cargoWant{passed: 3, ran: []string{"pkg|src/lib.rs - f (line 3)|pass", one[0], "pkg (doc-tests)|src/lib.rs - g (line 9)|pass"}}},
		{"the doc tests' header", headerA + start + "test one ... " + docs + "ok\n\n" + passed + start + "test src/lib.rs - f (line 3) ... ok\n\n" + passed,
			cargoWant{passed: 2, ran: []string{one[0], "pkg (doc-tests)|src/lib.rs - f (line 3)|pass"}}},
		{"nothing follows", headerA + start + "test one ... ok\n\n" + strings.TrimSuffix(passed, "\n") + headerB, cargoWant{passed: 1, ran: one}},
		{"nothing follows a test's line", headerA + start + "test one ... ok" + headerB, cargoWant{passed: 1, failed: 1, failures: []string{"pkg|"}, ran: one}},
		{"in what a failed test printed", headerA + failing("left side"+headerB+" and right side", "    one\n"), failed("left side and right side")},
		{"in a list of names", headerA + failing("boom", "    on"+headerB+"e\n"), failed("boom")},
		{"among the spaces of a list", headerA + failing("boom", "  "+headerB+"  one\n"), failed("boom")},
		// Cargo's word that a binary failed, and the lines that go with it.
		{"an error line", headerA + start + "test one ... error: test failed, to rerun pass `--lib`\nok\n\n" + passed,
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg|"}, ran: one}},
		{"an error line and its cause", headerA + start + "test one ... error: test failed, to rerun pass `--lib`\n\nCaused by:\n  process didn't exit successfully: `x` (exit status: 1)\nok\n\n" + passed,
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg|"}, ran: one}},
		{"an error line's cause between the halves", headerA + "\nr" + headerB + "error: test failed, to rerun pass `--lib`\n\nCaused by:\n  process didn't exit successfully: `x` (exit status: 1)\nunning 1 test\ntest one ... ok\n\n" + passed,
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg::b|"}, ran: []string{"pkg::b|one|pass"}}},
		// The blank line was the end of the line that was cut, and the next
		// line is cut too.
		{"a blank line after an error line, then another cut", headerA + "\nrunning 2 tests\ntest one ... okerror: test failed, to rerun pass `--lib`\n\nte" + headerB +
			"st three ... ok\n\ntest result: ok. 2 passed; 0 failed; 0 ignored; 0 measured;\n",
			cargoWant{passed: 2, failed: 1, failures: []string{"pkg|"}, ran: []string{"pkg|one|pass", "pkg|three|pass"}}},
		{"an error line and a header", headerA + start + "test one ... FAILED\n\nfailures:\n\nfailures:\n    one\n\ntest result: FAILED. 0 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out" +
			"error: test failed, to rerun pass `--lib`\n" + headerB + ";\n" + second,
			cargoWant{passed: 1, failed: 1, failures: []string{"pkg|one"}, ran: []string{"pkg|one|fail", two[1]}}},
		{"the count of targets", headerA + start + "test one ... error: 2 targets failed:\n    `--lib`\n    `--test b`\nok\n\n" + passed,
			cargoWant{passed: 1, ran: one}},
		// What cargo did not name is a test's text.
		{"a header of nothing built", headerA + start + "test one ... ok\nsaid" + unknown + "\n\n" + passed,
			cargoWant{passed: 1, unparsed: 1, ran: one}},
		{"doc tests of nothing built", headerA + start + "test one ... ok\nsaid   Doc-tests other\n\n" + passed,
			cargoWant{passed: 1, unparsed: 1, ran: one}},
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

func TestCargoTestSplitNeedsCargosMessages(t *testing.T) {
	in := headerA + "\nrunning 1 test\ntest one ... ok" + headerB + "\ntest result: ok. 1 passed; 0 failed; 0 ignored; 0 measured;\n"
	s, err := Read("cargo-test", strings.NewReader(in), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The line is read as it stands, which holds no result: the count comes
	// from the result line.
	checkCargo(t, s, cargoWant{passed: 1, unparsed: 1})
}

// Cargo's progress lines and first headers overtake its messages too, and a
// binary whose message is lost has no name.
func TestCargoTestSplitMessages(t *testing.T) {
	message := artifact("pkg", "test", "b", "b-2222")
	run := headerB + "\nrunning 1 test\ntest two ... ok\n\ntest result: ok. 1 passed; 0 failed; 0 ignored; 0 measured;\n"
	for name, between := range map[string]string{
		"compiling": "   Compiling pkg v0.1.0 (/w)\n",
		"finished":  "    Finished `test` profile [unoptimized + debuginfo] target(s) in 0.02s\n",
		"a header":  headerA,
		"several":   "   Compiling pkg v0.1.0 (/w)\n    Blocking waiting for file lock on build directory\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, at := range []int{len(`{"reason":"compiler-artifact",`), len(message) / 2, len(message) - 1} {
				s, err := Read("cargo-test", strings.NewReader(message[:at]+between+message[at:]+builtTwo+run), Options{})
				if err != nil {
					t.Fatal(err)
				}
				checkCargo(t, s, cargoWant{passed: 1, ran: []string{"pkg::b|two|pass"}})
			}
		})
	}
}

func TestCargoTestHoldsNoMoreThanALine(t *testing.T) {
	messages := artifact("pkg", "lib", "a", "a-1111") + builtTwo
	in := messages + "\nrunning 1 test\n" + strings.Repeat("0123456789"+headerA, 1000)
	s, err := Read("cargo-test", strings.NewReader(in), Options{MaxLineBytes: len(messages)})
	if err != nil {
		t.Fatal(err)
	}
	if s.Unparsed == 0 || s.Failed != 1 {
		t.Errorf("summary = %+v", s)
	}
}

const (
	finished = "    Finished `test` profile [unoptimized + debuginfo] target(s) in 0.35s\n"
	future   = "warning: the following packages contain code that will be rejected by a future version of Rust: dep v0.1.0 (file:///d#fcc6b8b8)\n"
	seeWhat  = "note: to see what the problems were, use the option `--future-incompat-report`, or run `cargo report future-incompatibilities --id 1`\n"
)

// What cargo writes between its last message and its first header can
// still be on its way when the first binary prints.
func TestCargoTestSplitByCargosLateLines(t *testing.T) {
	// The recorded run whose unit tests end their process, with cargo's
	// Finished line late enough to cut the line that says they began.
	exit0 := recordedCargo(t, "exit0")
	const (
		header  = "     Running unittests src/lib.rs (target/debug/deps/m-81c9f5d764ef8bf2)\n"
		recFin  = "    Finished `test` profile [unoptimized + debuginfo] target(s) in 0.35s\n"
		running = "\nrunning 2 tests\n"
	)
	if !strings.Contains(exit0, recFin+header+running) {
		t.Fatal("the recording is not as it was")
	}
	const (
		passed = "test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured;\n"
		one    = "\nrunning 1 test\ntest one ... ok\n\n" + passed
	)
	messages := artifact("pkg", "lib", "a", "a-1111") + builtTwo
	whole := cargoWant{passed: 1, ran: []string{"pkg|one|pass"}}
	// cut is a run whose line "running 1 test" one of cargo's lines cuts.
	cut := func(late string) string {
		return messages + "\nrunni" + late + headerA + "ng 1 test\ntest one ... ok\n\n" + passed
	}
	tests := []struct {
		name string
		in   string
		want cargoWant
	}{
		{"a binary that ended early", strings.Replace(exit0, recFin+header+running, "\nrunni"+recFin+header+"ng 2 tests\n", 1),
			cargoWant{passed: 1, failed: 1, failures: []string{"m|"}, ran: []string{"m::it|after|pass"}}},
		{"Finished", cut(finished), whole},
		{"Finished, of a custom profile, after minutes", cut("    Finished `ci-test` profile [optimized] target(s) in 2m 05s\n"), whole},
		{"Finished, as older cargo has it", cut("    Finished test [unoptimized + debuginfo] target(s) in 0.58s\n"), whole},
		{"a report of future incompatibilities", cut(future), whole},
		{"its note", cut(seeWhat), whole},
		{"all of them", messages + "\nrunni" + finished + future + seeWhat + headerA + "ng 1 test\ntest one ... ok\n\n" + passed, whole},
		{"each cutting a line", messages + "\nr" + finished + "unn" + future + "ing" + seeWhat + " 1 " + headerA + "test\ntest one ... ok\n\n" + passed, whole},
		{"a count of warnings", cut("warning: `pkg` (lib test) generated 2 warnings (run `cargo fix --lib -p pkg --tests` to apply 1 suggestion)\n"), whole},
		{"a count of warnings of a test target", cut("warning: `pkg` (test \"it\") generated 1 warning (1 duplicate)\n"), whole},
		{"a package being compiled", cut("   Compiling pkg v0.1.0 (/w/a b)\n"), whole},
		{"a wait for a lock", cut("    Blocking waiting for file lock on artifact directory\n"), whole},
		// Once a binary has a header, or cargo has said it finished, or no
		// message names what was built, the words are a test's.
		{"Finished after a header", messages + headerA + "\nrunning 1 test\ntest one ... ok\nsaid" + finished + "\n" + passed,
			cargoWant{passed: 1, unparsed: 1, ran: whole.ran}},
		{"Finished a second time", messages + finished + "\nrunni" + finished + "ng 1 test\n" + headerA + one,
			cargoWant{passed: 1, ran: whole.ran}},
		{"Finished with more after it", messages + "\nrunni" + strings.TrimSuffix(finished, "\n") + " or so\n" + headerA + "ng 1 test\n", cargoWant{}},
		{"Finished with no messages", builtTwo + "\nrunni" + finished + headerA + "ng 1 test\n", cargoWant{}},
		// The rest of a cut name can begin with the word of a diagnostic.
		// The unit tests' header comes after their empty block, and merged
		// doc tests have two blocks, so the counts settle nothing.
		{"a header after an empty block, and two blocks of doc tests",
			artifact("pkg", "lib", "a", "a-1111") + artifact("pkg", "test", "b", "b-2222") + builtTwo +
				"\nrunning 0 tests\n\ntest result: ok. 0 passed; 0 failed; 0 ignored; 0 measured;\n" + headerA +
				"\nrunning 1 test\ntest src/lib.rs - f (line 3) ... ok\n\n   Doc-tests a\n" + passed +
				"\nrunning 1 test\ntest src/lib.rs - g (line 9) ... ok\n\n" + passed,
			cargoWant{passed: 2, ran: []string{"pkg (doc-tests)|src/lib.rs - f (line 3)|pass", "pkg (doc-tests)|src/lib.rs - g (line 9)|pass"}}},
		{"a name that goes on with error::", messages + headerA + "\nrunning 1 test\ntest my::" + headerA + "error::case ... ok\n\n" + passed,
			cargoWant{passed: 1, ran: []string{"pkg|my::error::case|pass"}}},
		{"a name that goes on with warning::", messages + headerA + "\nrunning 1 test\ntest my::" + headerA + "warning::case ... ok\n\n" + passed,
			cargoWant{passed: 1, ran: []string{"pkg|my::warning::case|pass"}}},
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

// A piece of a merged output: a line of cargo's on stderr, with what follows
// it there as one write, and how much of stdout was written before it.
type cargoWrite struct {
	after int
	text  string
}

// apartOutput takes a merged output back into its two streams.
func apartOutput(merged string) (stdout string, stderr []cargoWrite) {
	var out strings.Builder
	failed := false // the last line of stderr was cargo's error
	building := true
	for _, line := range strings.SplitAfter(merged, "\n") {
		bare := strings.TrimSuffix(line, "\n")
		building = building && !strings.Contains(bare, `"build-finished"`)
		switch {
		// Before the build is done, what is no message is cargo's: its
		// diagnostics come in one write each.
		case building && line != "" && !strings.HasPrefix(bare, "{") && !isCargoStatus(bare):
			if len(stderr) == 0 || stderr[len(stderr)-1].after != out.Len() || strings.HasPrefix(bare, "warning") {
				stderr = append(stderr, cargoWrite{out.Len(), line})
			} else {
				stderr[len(stderr)-1].text += line
			}
		case failed && (bare == "Caused by:" || bare == "" && line != "" || strings.HasPrefix(bare, "  process ") || strings.HasPrefix(bare, "    `")):
			stderr[len(stderr)-1].text += line
		case parseCargoHeader(bare) != nil || isCargoStatus(bare) || cargoFailedRE.MatchString(bare):
			stderr = append(stderr, cargoWrite{out.Len(), line})
			failed = strings.HasPrefix(bare, "error: ")
		default:
			out.WriteString(line)
			failed = false
		}
	}
	return out.String(), stderr
}

// lateness is how far behind stdout one of cargo's lines is taken to arrive.
const lateness = 600

// moved merges the streams again with each write of cargo's moved a random
// way, the writes kept in their order: none passes another, and a late one
// holds back those after it. A write can come earlier into stdout, as far as
// it likes, or, once the build is done, later.
func moved(r *rand.Rand, stdout string, stderr []cargoWrite) string {
	built := strings.Index(stdout, `"build-finished"`)
	var out strings.Builder
	done := 0
	for _, w := range stderr {
		far := []int{2, 16, 100, lateness, len(stdout) + 1}[r.IntN(5)]
		at := w.after - r.IntN(far)
		if built >= 0 && w.after > built && r.IntN(2) == 0 {
			at = min(w.after+r.IntN(min(far, lateness)+1), len(stdout))
		}
		at = max(done, at)
		out.WriteString(stdout[done:at])
		out.WriteString(w.text)
		done = at
	}
	out.WriteString(stdout[done:])
	return out.String()
}

// verdict is what a summary says, in an order that does not depend on which
// block came first.
func verdict(s Summary) string {
	var out []string
	for _, f := range s.Failures {
		text := f.Output
		if f.Test == "" {
			text = "" // the end of a binary's text holds what came after
		}
		out = append(out, "failure "+f.Package+"|"+f.Test+"|"+text)
	}
	out = append(out, ranNames(s)...)
	slices.Sort(out)
	return fmt.Sprintf("passed %d failed %d skipped %d truncated %v\n%s", s.Passed, s.Failed, s.Skipped, s.Truncated, strings.Join(out, "\n"))
}

// manyBinaries is a good run of a workspace as cargo prints it: unit tests,
// integration tests of several tests each, and doc tests.
func manyBinaries() string {
	var head, run strings.Builder
	head.WriteString(artifact("pkg", "lib", "a", "a-1111"))
	for i := range 12 {
		name := "t" + strconv.Itoa(i)
		head.WriteString("   Compiling dep" + name + " v0.1.0\n")
		head.WriteString(artifact("pkg", "test", name, name+"-22"+strconv.Itoa(i)))
	}
	head.WriteString(builtTwo + "    Finished `test` profile [unoptimized + debuginfo] target(s) in 1.00s\n")
	block := func(tests []string, ignored int) {
		fmt.Fprintf(&run, "\nrunning %d test%s\n", len(tests), map[bool]string{true: "", false: "s"}[len(tests) == 1])
		for i, test := range tests {
			result := "ok"
			if i < ignored {
				result = "ignored, not now"
			}
			fmt.Fprintf(&run, "test %s ... %s\n", test, result)
		}
		fmt.Fprintf(&run, "\ntest result: ok. %d passed; 0 failed; %d ignored; 0 measured; 0 filtered out; finished in 0.00s\n\n", len(tests)-ignored, ignored)
	}
	run.WriteString("     Running unittests src/lib.rs (target/debug/deps/a-1111)\n")
	block([]string{"unit::one", "unit::two"}, 0)
	for i := range 12 {
		name := "t" + strconv.Itoa(i)
		fmt.Fprintf(&run, "     Running tests/%s.rs (target/debug/deps/%s-22%d)\n", name, name, i)
		var tests []string
		for j := range i % 4 {
			tests = append(tests, fmt.Sprintf("test_%d::case_%d", i, j))
		}
		block(tests, min(i%3/2, len(tests)))
	}
	run.WriteString("   Doc-tests a\n")
	block([]string{"src/lib.rs - f (line 3)", "src/lib.rs - g (line 9)"}, 0)
	return head.String() + run.String()
}

// Wherever cargo's lines land in what the binaries print, early or late, a
// run reads as it does with them in their places.
func TestCargoTestReadsOvertakenHeaders(t *testing.T) {
	seeds := 2000
	if testing.Short() {
		seeds = 100
	}
	outputs := map[string]string{"many": manyBinaries()}
	for _, name := range []string{"pass", "workspace", "fail", "ignored", "doctests", "edition2024", "onethread", "child", "nested", "lone", "harness", "exit0", "abort"} {
		outputs[name] = recordedCargo(t, name)
	}
	// What holds of each. A run that does not pass must never come to; where
	// no more can be held, the reason.
	const (
		same    = iota // the whole summary, the text of each failure included
		results        // the counts and the names of the results
		counts         // the counts
		never          // only that it does not pass
	)
	holds := map[string]int{
		// A binary with its own harness prints no block, so the headers
		// cannot be paired with the blocks, and one that comes early misnames
		// the block ahead of it.
		"harness": counts,
		// A failed test's printed text can keep lines of cargo's that land at
		// the start of a line in it.
		"fail": results, "ignored": results, "doctests": results, "edition2024": results, "onethread": results, "workspace": results,
		// The process's run is told from the next binary's by cargo having
		// gone on, which a header that comes early says falsely: the run a
		// test started is then taken for the next binary's.
		"child": same, "nested": never, "lone": same,
		// The binary ended with no result: a header that comes early makes
		// the next binary's run look like one a test started.
		"exit0": never, "abort": never,
	}
	for name, merged := range outputs {
		t.Run(name, func(t *testing.T) {
			want, err := Read("cargo-test", strings.NewReader(merged), Options{})
			if err != nil {
				t.Fatal(err)
			}
			stdout, stderr := apartOutput(merged)
			if len(stderr) < 3 {
				t.Fatalf("%d writes on stderr", len(stderr))
			}
			for seed := range seeds {
				shuffled := moved(rand.New(rand.NewPCG(uint64(seed), 1)), stdout, stderr)
				got, err := Read("cargo-test", strings.NewReader(shuffled), Options{})
				if err != nil {
					t.Fatal(err)
				}
				var bad bool
				switch {
				case want.Failed > 0 && got.Failed == 0:
					t.Fatalf("seed %d: passes: %s\n%s", seed, verdict(got), shuffled)
				case holds[name] == same:
					bad = verdict(got) != verdict(want)
				case holds[name] == results:
					bad = got.Passed != want.Passed || got.Failed != want.Failed || !slices.Equal(ranNames(got), ranNames(want))
				case holds[name] == counts:
					bad = got.Passed != want.Passed || got.Failed < want.Failed || got.Skipped != want.Skipped
				}
				if bad {
					t.Fatalf("seed %d:\n%s\nwant:\n%s\n%s", seed, verdict(got), verdict(want), shuffled)
				}
			}
		})
	}
}
