package reader

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// goCases are small Go modules whose `go test -json` output is recorded
// in testdata. TestGenerate rewrites the files when GENERATE_TESTDATA is
// set, with the real toolchain; the other tests read the recordings.
var goCases = map[string]struct {
	files map[string]string
	args  []string
}{
	"pass":       {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n"}, nil},
	"fail":       {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\nfunc TestBad(t *testing.T) { t.Errorf(\"want 1, got %d\", 2) }\n"}, nil},
	"panic":      {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\nfunc TestBoom(t *testing.T) { var m map[string]int; m[\"x\"] = 1 }\n"}, nil},
	"build":      {map[string]string{"a.go": "package m\nfunc F() int { return \"x\" }\n", "a_test.go": "package m\nimport \"testing\"\nfunc TestA(t *testing.T) { F() }\n"}, nil},
	"subtests":   {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestParent(t *testing.T) {\n\tt.Run(\"one\", func(t *testing.T) {})\n\tt.Run(\"two\", func(t *testing.T) { t.Fatal(\"nope\") })\n}\nfunc TestAfter(t *testing.T) {}\n"}, nil},
	"skip":       {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestSkipped(t *testing.T) { t.Skip(\"later\") }\nfunc TestRan(t *testing.T) {}\n"}, nil},
	"xtest":      {map[string]string{"a.go": "package m\nfunc F() int { return 1 }\n", "a_test.go": "package m\nimport \"testing\"\nfunc TestIn(t *testing.T) {}\n", "x_test.go": "package m_test\nimport (\"testing\"; \"example.com/m\")\nfunc TestOut(t *testing.T) { if m.F() != 1 { t.Fatal(\"x\") } }\n"}, nil},
	"initexit":   {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) { t.Fatal(\"would fail\") }\n", "zz_test.go": "package m\nimport \"os\"\nfunc init() { os.Exit(0) }\n"}, nil},
	"nomain":     {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestA(t *testing.T) { t.Fatal(\"would fail\") }\n", "zz_test.go": "package m\nimport \"testing\"\nfunc TestMain(m *testing.M) {}\n"}, nil},
	"skiphelper": {map[string]string{"a_test.go": "package m\nimport \"testing\"\nfunc TestH(t *testing.T) { skipIt(t) }\nfunc TestOwn(t *testing.T) { t.Skip(\"mine\") }\n", "h_test.go": "package m\nimport \"testing\"\nfunc skipIt(t *testing.T) { t.Skip(\"helper\") }\n"}, nil},
	"skipsource": {map[string]string{"a.go": "package m\nimport \"testing\"\nfunc Require(t *testing.T) { t.Skip(\"source says not ready\") }\n", "a_test.go": "package m\nimport \"testing\"\nfunc TestNeedsImpl(t *testing.T) { Require(t) }\nfunc TestOK(t *testing.T) {}\n"}, nil},
	"timeout":    {map[string]string{"a_test.go": "package m\nimport (\"testing\"; \"time\")\nfunc TestSlow(t *testing.T) { time.Sleep(10 * time.Second) }\n"}, []string{"-timeout", "1s"}},
}

func TestGenerate(t *testing.T) {
	if os.Getenv("GENERATE_TESTDATA") == "" {
		t.Skip("set GENERATE_TESTDATA to record the go test -json outputs")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	for name, c := range goCases {
		dir := t.TempDir()
		files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.22\n"}
		for k, v := range c.files {
			files[k] = v
		}
		for k, v := range files {
			if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		args := append([]string{"test", "-json", "-count=1"}, c.args...)
		cmd := exec.Command("go", append(args, "./...")...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
		out, _ := cmd.Output() // a failing run exits non-zero
		target := filepath.Join("testdata", "gotest-"+name+".jsonl")
		if _, err := os.Stat(target); err == nil && os.Getenv("GENERATE_TESTDATA") != "all" {
			continue // keep the recording; GENERATE_TESTDATA=all rewrites it
		}
		if err := os.WriteFile(target, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
