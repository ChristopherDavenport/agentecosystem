package checks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

func TestScanTestFile(t *testing.T) {
	tests := []struct {
		name        string
		src         string
		want        []string
		pkg         string
		constrained bool
	}{
		{"plain", "package m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n", []string{"TestA", "TestB"}, "m", false},
		{"not tests", `package m
import "testing"
func TestMain(m *testing.M) {}
func Testfoo(t *testing.T) {}
func BenchmarkA(b *testing.B) {}
func FuzzA(f *testing.F) {}
func ExampleA() {}
func (x X) TestM(t *testing.T) {}
func TestWrong(t *testing.B) {}
func TestTwo(t *testing.T, x int) {}
func TestRet(t *testing.T) int { return 1 }
func TestGen[T any](t *testing.T) {}
func helper(t *testing.T) {}
func Test(t *testing.T) {}
func Test_x(t *testing.T) {}
func TestÜber(t *testing.T) {}
`, []string{"Test", "Test_x", "TestÜber"}, "m", false},
		{"external package", "package m_test\nimport \"testing\"\nfunc TestOut(t *testing.T) {}\n", []string{"TestOut"}, "m_test", false},
		{"aliased import", "package m\nimport tt \"testing\"\nfunc TestA(t *tt.T) {}\nfunc TestB(t *testing.T) {}\n", []string{"TestA"}, "m", false},
		{"go:build", "//go:build integration\n\npackage m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", []string{"TestA"}, "m", true},
		{"+build", "// +build linux\n\npackage m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", []string{"TestA"}, "m", true},
		{"a comment that is not a constraint", "// Package m talks about //go:build in prose.\npackage m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", []string{"TestA"}, "m", false},
		{"skip in own body", "package m\nimport \"testing\"\nfunc TestA(t *testing.T) { if x { t.Skip() } }\nfunc TestB(t *testing.T) { t.Run(\"s\", func(t *testing.T) { t.Skipf(\"%d\", 1) }) }\nfunc TestC(t *testing.T) { helper(t) }\nfunc TestD(t *testing.T) { b.SkipNow() }\nfunc TestE(t *testing.T) { Skip() }\n", []string{"TestA", "TestB", "TestC", "TestD", "TestE"}, "m", false},
		{"body-less declaration", "package m\nimport \"testing\"\nfunc TestA(t *testing.T)\n", nil, "m", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := scanTestFile("x_test.go", []byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "skip in own body" {
				if !got.maySkip["TestA"] || !got.maySkip["TestB"] || got.maySkip["TestC"] || !got.maySkip["TestD"] || got.maySkip["TestE"] {
					t.Fatalf("maySkip = %v", got.maySkip)
				}
			}
			if !slices.Equal(got.tests, tt.want) || got.pkg != tt.pkg || got.constrained != tt.constrained {
				t.Fatalf("got %+v, want %v %s %v", got, tt.want, tt.pkg, tt.constrained)
			}
		})
	}
	if _, err := scanTestFile("bad_test.go", []byte("this is not go")); err == nil {
		t.Fatal("a file that does not parse was accepted")
	}
}

func TestNameConstrained(t *testing.T) {
	for file, want := range map[string]bool{
		"a_test.go": false, "a_linux_test.go": true, "a_arm64_test.go": true, "a_linux_amd64_test.go": true,
		"linux_test.go": false, "a_b_test.go": false, "a_windows_test.go": true, "a_darwinx_test.go": false,
	} {
		if got := nameConstrained(file); got != want {
			t.Errorf("nameConstrained(%q) = %v, want %v", file, got, want)
		}
	}
}

func TestModuleOf(t *testing.T) {
	for in, want := range map[string]string{
		"module example.com/m\n\ngo 1.22\n":            "example.com/m",
		"// c\nmodule \"example.com/q\" // trailing\n": "example.com/q",
		"modulex y\nmodule\texample.com/t\n":           "example.com/t",
		"go 1.22\n":                                    "",
		"module `example.com/b`\n":                     "example.com/b",
	} {
		got, ok := moduleOf(strings.NewReader(in))
		if got != want || ok != (want != "") {
			t.Errorf("moduleOf(%q) = %q, %v", in, got, ok)
		}
	}
}

func mapTree(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

const modm = "module example.com/m\n\ngo 1.22\n"

func tf(pkg string, tests ...string) string {
	var b strings.Builder
	b.WriteString("package " + pkg + "\nimport \"testing\"\n")
	for _, n := range tests {
		b.WriteString("func " + n + "(t *testing.T) {}\n")
	}
	return b.String()
}

func TestExpectedTests(t *testing.T) {
	files := map[string]string{
		"go.mod":                modm,
		"a_test.go":             tf("m", "TestA", "TestB"),
		"x_test.go":             tf("m_test", "TestOut"),
		"sub/s_test.go":         tf("sub", "TestS"),
		"sub/deep/d_test.go":    tf("deep", "TestD"),
		"testdata/t_test.go":    tf("x", "TestNo1"),
		"vendor/v/v_test.go":    tf("v", "TestNo2"),
		".hid/h_test.go":        tf("h", "TestNo3"),
		"_skip/u_test.go":       tf("u", "TestNo4"),
		"nested/go.mod":         "module example.com/other\n",
		"nested/n_test.go":      tf("n", "TestNo5"),
		"c_test.go":             "//go:build integration\n\n" + tf("m", "TestInteg"),
		"d_linux_test.go":       tf("m", "TestLinux1", "TestLinux2"),
		"broken_test.go":        "package m\nfunc TestBroken(",
		"sub/notatest.go":       tf("sub", "TestNo6"),
		"sub/Test_dir_test.txt": tf("sub", "TestNo7"),
	}
	exp, notes := expectedTests(mapTree(files), "")
	want := []Expected{
		{Package: "example.com/m", Tests: []string{"TestA", "TestB", "TestOut"}},
		{Package: "example.com/m/sub", Tests: []string{"TestS"}},
		{Package: "example.com/m/sub/deep", Tests: []string{"TestD"}},
	}
	if fmt.Sprint(exp) != fmt.Sprint(want) {
		t.Fatalf("expect = %v, want %v", exp, want)
	}
	all := strings.Join(notes, "\n")
	if !strings.Contains(all, "3 tests in files a default build may not include") || !strings.Contains(all, "broken_test.go does not parse") {
		t.Fatalf("notes = %q", all)
	}

	// The same project in a directory: packages are the module path
	// joined with the directory below the project.
	moved := fstest.MapFS{}
	for k, v := range mapTree(files) {
		moved["svc/"+k] = v
	}
	exp2, _ := expectedTests(moved, "svc")
	if fmt.Sprint(exp2) != fmt.Sprint(want) {
		t.Fatalf("expect in a directory = %v", exp2)
	}
	// And a module in a subdirectory of a bigger one: a nested module's
	// own tests are listed under its own path.
	exp3, _ := expectedTests(mapTree(files), "nested")
	if len(exp3) != 1 || exp3[0].Package != "example.com/other" {
		t.Fatalf("nested = %v", exp3)
	}
}

func TestExpectedTestsGuardOff(t *testing.T) {
	// Too many tests.
	var b strings.Builder
	b.WriteString("package m\nimport \"testing\"\n")
	for i := range maxExpectedNames + 1 {
		fmt.Fprintf(&b, "func TestN%d(t *testing.T) {}\n", i)
	}
	exp, notes := expectedTests(mapTree(map[string]string{"go.mod": modm, "big_test.go": b.String()}), "")
	if exp != nil || len(notes) != 1 || !strings.Contains(notes[0], "too many tests") || !strings.Contains(notes[0], "guard") {
		t.Fatalf("expect = %v, notes = %v", exp, notes)
	}
	// Too many test files.
	files := map[string]string{"go.mod": modm}
	for i := range maxTestFiles + 1 {
		files[fmt.Sprintf("f%d_test.go", i)] = "package m\n"
	}
	exp, notes = expectedTests(mapTree(files), "")
	if exp != nil || len(notes) != 1 || !strings.Contains(notes[0], "too many test files") {
		t.Fatalf("expect = %v, notes = %v", exp, notes)
	}
	// No go.mod, no module line, a file over the size bound.
	for name, files := range map[string]map[string]string{
		"no go.mod": {"a_test.go": tf("m", "TestA")},
		"no module": {"go.mod": "go 1.22\n", "a_test.go": tf("m", "TestA")},
	} {
		exp, notes := expectedTests(mapTree(files), "")
		if exp != nil || len(notes) != 1 || !strings.Contains(notes[0], "guard") {
			t.Errorf("%s: expect = %v, notes = %v", name, exp, notes)
		}
	}
	big := map[string]string{"go.mod": modm, "big_test.go": tf("m", "TestA") + "//" + strings.Repeat("x", maxTestFileBytes)}
	exp, notes = expectedTests(mapTree(big), "")
	if len(exp) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "big_test.go was not read") {
		t.Fatalf("expect = %v, notes = %v", exp, notes)
	}
}

func recordedRun(t *testing.T, name string) reader.Summary {
	t.Helper()
	f, err := os.Open("../reader/testdata/gotest-" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := reader.Read("go-test-json", f, reader.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestJudgeOnRecordedRuns(t *testing.T) {
	m := func(tests ...string) []Expected { return []Expected{{Package: "example.com/m", Tests: tests}} }
	tests := []struct {
		name                     string
		expect                   []Expected
		missing, failed, skipped string
	}{
		{"pass", m("TestA", "TestB"), "", "", ""},
		{"skip", []Expected{{Package: "example.com/m", Tests: []string{"TestRan", "TestSkipped"}, MaySkip: []string{"TestSkipped"}}}, "", "", ""},
		{"fail", m("TestBad", "TestOK"), "", "example.com/m.TestBad", ""},
		{"xtest", m("TestIn", "TestOut"), "", "", ""},
		// An os.Exit(0) in an init: go test -json reports the package as
		// passed and no test at all.
		{"initexit", m("TestA", "TestB"), "example.com/m.TestA,example.com/m.TestB", "", ""},
		// A TestMain that never calls m.Run.
		{"nomain", m("TestA"), "example.com/m.TestA", "", ""},
		{"subtests", m("TestAfter", "TestParent"), "", "example.com/m.TestParent", ""},
		{"pass", append(m("TestA"), Expected{Package: "example.com/other", Tests: []string{"TestX"}}), "example.com/other.TestX", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := recordedRun(t, tt.name)
			missing, failed, skipped := Judge(tt.expect, s)
			if strings.Join(missing, ",") != tt.missing || strings.Join(failed, ",") != tt.failed || strings.Join(skipped, ",") != tt.skipped {
				t.Fatalf("missing %v, failed %v, skipped %v; ran %+v", missing, failed, skipped, s.Ran)
			}
		})
	}
}

func TestJudgeHandlesRepeatsAndNothing(t *testing.T) {
	s := reader.Summary{Ran: []reader.Result{
		{Package: "p", Test: "T", Outcome: "pass"}, {Package: "p", Test: "T", Outcome: "fail"}, {Package: "p", Test: "U", Outcome: "pass"},
	}}
	missing, failed, skipped := Judge([]Expected{{Package: "p", Tests: []string{"T", "U", "V"}}}, s)
	if strings.Join(missing, ",") != "p.V" || strings.Join(failed, ",") != "p.T" || skipped != nil {
		t.Fatalf("missing %v, failed %v, skipped %v", missing, failed, skipped)
	}
	if m, f, k := Judge(nil, s); m != nil || f != nil || k != nil {
		t.Fatal("nothing expected, something named")
	}
}

func TestGoExtrasRemoveManifestsAndEnv(t *testing.T) {
	tests := []struct {
		name   string
		files  []string
		dir    string
		remove []string
	}{
		{"all absent", []string{"go.mod"}, "", []string{"go.work", "go.work.sum", "vendor", "vendor/**"}},
		{"go.work present", []string{"go.mod", "go.work"}, "", []string{"go.work.sum", "vendor", "vendor/**"}},
		{"vendor present", []string{"go.mod", "vendor/modules.txt"}, "", []string{"go.work", "go.work.sum"}},
		{"in a directory", []string{"svc/go.mod"}, "svc", []string{"go.work", "go.work.sum", "svc/vendor", "svc/vendor/**"}},
		{"all present", []string{"go.mod", "go.work", "go.work.sum", "vendor/x"}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, _, err := Discover(context.Background(), tree(tt.files...), Options{Kinds: []string{"test", "vet"}})
			if err != nil || len(ds) == 0 {
				t.Fatalf("checks = %v, %v", names(ds), err)
			}
			for _, d := range ds {
				if d.Dir != tt.dir {
					continue
				}
				p := d.Default.Plan
				if !slices.Equal(p.Remove, tt.remove) {
					t.Errorf("%s: remove = %v, want %v", d.Name, p.Remove, tt.remove)
				}
				if err := p.Check(); err != nil {
					t.Errorf("%s: %v", d.Name, err)
				}
				want := []string{filepath.ToSlash(filepath.Join(tt.dir, "go.mod")), filepath.ToSlash(filepath.Join(tt.dir, "go.sum"))}
				if tt.name == "all present" {
					want = append(want, "go.work", "go.work.sum")
				}
				if tt.name == "go.work present" {
					want = append(want, "go.work")
				}
				if !slices.Equal(d.Default.Manifests, want) {
					t.Errorf("%s: manifests = %v, want %v", d.Name, d.Default.Manifests, want)
				}
				for _, c := range append(slices.Clone(p.Run), p.Baseline.Build...) {
					e, ok := c.Env["GOFLAGS"]
					if c.Env["GOTOOLCHAIN"] != "auto" || c.Env["GOENV"] != "off" || !ok || e != "" || len(c.Env) != 3 {
						t.Errorf("%s: env = %v", d.Name, c.Env)
					}
					if c.Dir != tt.dir {
						t.Errorf("%s: dir = %q", d.Name, c.Dir)
					}
				}
			}
		})
	}
}

func TestDiscoverFillsExpectForTheTestCheckOnly(t *testing.T) {
	fsys := mapTree(map[string]string{"go.mod": modm, "a_test.go": tf("m", "TestA")})
	ds, _, err := Discover(context.Background(), fsys, Options{})
	if err != nil || len(ds) != 2 {
		t.Fatalf("checks = %v, %v", names(ds), err)
	}
	for _, d := range ds {
		hasExpect := len(d.Default.Expect) == 1 && d.Default.Expect[0].Package == "example.com/m"
		if hasExpect != (d.Default.Kind == "test") {
			t.Errorf("%s: expect = %v", d.Name, d.Default.Expect)
		}
	}
}

// TestExpectAgreesWithARealRun builds the modules of the recorded cases,
// runs go test -json, and holds the run to the list Discover derived.
func TestExpectAgreesWithARealRun(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	cases := []struct {
		name                     string
		files                    map[string]string
		missing, failed, skipped int
	}{
		{"normal", map[string]string{"a_test.go": tf("m", "TestA", "TestB"), "x_test.go": tf("m_test", "TestOut"), "sub/s_test.go": tf("sub", "TestS")}, 0, 0, 0},
		{"skip", map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestSk(t *testing.T) { t.Skip(\"x\") }\nfunc TestOK(t *testing.T) {}\n"}, 0, 0, 0},
		{"one fails", map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestBad(t *testing.T) { t.Fatal(\"x\") }\nfunc TestOK(t *testing.T) {}\n"}, 0, 1, 0},
		{"init exits", map[string]string{"a_test.go": tf("m", "TestA", "TestB"), "zz_test.go": "package m\nimport \"os\"\nfunc init() { os.Exit(0) }\n"}, 2, 0, 0},
		{"helper skips", map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestH(t *testing.T) { skipIt(t) }\nfunc TestOwn(t *testing.T) { t.Skip(\"mine\") }\n", "h_test.go": "package m\nimport \"testing\"\nfunc skipIt(t *testing.T) { t.Skip(\"h\") }\n"}, 0, 0, 1},
		{"source skips", map[string]string{"a.go": "package m\nimport \"testing\"\nfunc Require(t *testing.T) { t.Skip(\"x\") }\n", "a_test.go": "package m\nimport \"testing\"\nfunc TestN(t *testing.T) { Require(t) }\n"}, 0, 0, 1},
		{"main never runs", map[string]string{"a_test.go": tf("m", "TestA"), "zz_test.go": "package m\nimport \"testing\"\nfunc TestMain(m *testing.M) {}\n"}, 1, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.files["go.mod"] = modm
			for name, content := range c.files {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ds, _, err := Discover(context.Background(), os.DirFS(dir), Options{Kinds: []string{"test"}})
			if err != nil || len(ds) != 1 {
				t.Fatalf("checks = %v, %v", names(ds), err)
			}
			cmd := exec.Command("go", "test", "-json", "-count=1", "./...")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off")
			out, _ := cmd.Output()
			s, err := reader.Read("go-test-json", strings.NewReader(string(out)), reader.Options{})
			if err != nil {
				t.Fatal(err)
			}
			missing, failed, skipped := Judge(ds[0].Default.Expect, s)
			if len(missing) != c.missing || len(failed) != c.failed || len(skipped) != c.skipped {
				t.Fatalf("missing %v, failed %v, skipped %v; expect %v; output %s", missing, failed, skipped, ds[0].Default.Expect, out)
			}
		})
	}
}

// TestGoChecksFollowTheProjectsGoVersion runs the derived commands' own
// environment, offline and with an empty module cache: a project that asks
// for a newer Go has go look for that toolchain, where GOTOOLCHAIN=local
// would refuse the module, and an older one runs on the installed go.
func TestGoChecksFollowTheProjectsGoVersion(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	tests := []struct {
		name, mod string
		wantErr   string // in the output; "" is a run that succeeds
	}{
		{"older go line", "module example.com/m\n\ngo 1.21\n", ""},
		{"newer go line", "module example.com/m\n\ngo 1.999.1\n", "download go1.999.1"},
		{"newer toolchain line", "module example.com/m\n\ngo 1.21\n\ntoolchain go1.999.2\n", "download go1.999.2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(tt.mod), 0o644); err != nil {
				t.Fatal(err)
			}
			ds, _, err := Discover(context.Background(), os.DirFS(dir), Options{Kinds: []string{"test"}})
			if err != nil || len(ds) != 1 {
				t.Fatalf("checks = %v, %v", names(ds), err)
			}
			cmd := exec.Command("go", "list", "-m")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOMODCACHE="+t.TempDir())
			for k, v := range ds[0].Default.Plan.Run[0].Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			out, err := cmd.CombinedOutput()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(string(out), tt.wantErr) {
				t.Fatalf("err = %v, output %q does not hold %q", err, out, tt.wantErr)
			}
		})
	}
}

func FuzzScanTestFile(f *testing.F) {
	f.Add([]byte("package m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n"))
	f.Add([]byte("//go:build x\n\npackage m_test\nfunc Test"))
	f.Add([]byte("package\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, _ := scanTestFile("f_test.go", data)
		for _, n := range got.tests {
			if !isTestName(n) {
				t.Fatalf("%q is not a test name", n)
			}
		}
	})
}
