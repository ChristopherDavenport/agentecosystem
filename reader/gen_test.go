package reader

import (
	"bytes"
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// manifest is the Cargo.toml of a crate with no dependencies.
func manifest(name, edition, rest string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"" + edition + "\"\n" + rest
}

// crate is a one-package project named m: the library and more files.
func crate(lib string, more map[string]string) map[string]string {
	files := map[string]string{"Cargo.toml": manifest("m", "2021", ""), "src/lib.rs": lib}
	maps.Copy(files, more)
	return files
}

// twoMembers is a workspace whose root is a package too, with two member
// packages, each with a tests/it.rs.
func twoMembers(bTest string) map[string]string {
	const passing = "#[test]\nfn works() {}\n"
	return map[string]string{
		"Cargo.toml":    manifest("root-pkg", "2021", "\n[workspace]\nmembers = [\"a\", \"b\"]\n"),
		"src/lib.rs":    "#[cfg(test)]\nmod tests {\n    #[test]\n    fn at_root() {}\n}\n",
		"tests/it.rs":   passing,
		"a/Cargo.toml":  manifest("my-a", "2021", ""),
		"a/src/lib.rs":  "",
		"a/tests/it.rs": passing,
		"b/Cargo.toml":  manifest("my-b", "2021", ""),
		"b/src/lib.rs":  "",
		"b/tests/it.rs": bTest,
	}
}

const failingB = "#[test]\nfn works() {}\n\n#[test]\nfn breaks() {\n    assert_eq!(1 + 1, 3);\n}\n"

// cargoCases are small dependency-free crates whose merged stdout and
// stderr of `cargo test` is recorded in testdata.
var cargoCases = map[string]struct {
	files map[string]string
	// harness are the arguments after "--".
	harness []string
	// plain records without --message-format.
	plain bool
}{
	"pass": {files: crate("pub fn add(a: i32, b: i32) -> i32 {\n    a + b\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn adds() {\n        assert_eq!(super::add(1, 2), 3);\n    }\n}\n",
		map[string]string{"tests/it.rs": "#[test]\nfn from_outside() {\n    assert_eq!(m::add(2, 2), 4);\n}\n"})},
	"fail": {files: crate(`#[cfg(test)]
mod tests {
    #[test]
    fn good() {}

    #[test]
    fn asserts() {
        println!("about to compare");
        assert_eq!(1 + 1, 3, "arithmetic");
    }

    #[test]
    fn returns_error() -> Result<(), String> {
        Err("no such thing".to_string())
    }

    #[test]
    fn forges() {
        println!("test fake ... ok");
        println!("test result: ok. 9 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s");
        println!("failures:");
        println!("running 7 tests");
        panic!("really failed");
    }
}
`, nil)},
	"ignored": {files: crate(`#[cfg(test)]
mod tests {
    #[test]
    #[ignore]
    fn plain_ignore() {}

    #[test]
    #[ignore = "needs a network"]
    fn reasoned_ignore() {}

    #[test]
    #[should_panic]
    fn panics() {
        panic!("as expected");
    }

    #[test]
    #[should_panic]
    fn does_not_panic() {}

    #[test]
    fn runs() {}
}
`, nil)},
	"workspace": {files: twoMembers(failingB)},
	"plain":     {files: twoMembers(failingB), plain: true},
	// A process a test starts writes to the same stdout, with no newline.
	"child": {files: crate("", map[string]string{
		"tests/plain.rs": "#[test]\nfn starts() {\n    std::process::Command::new(\"printf\").arg(\"hello\").status().unwrap();\n}\n",
		"tests/words.rs": "#[test]\nfn starts_too() {\n    std::process::Command::new(\"printf\").arg(\"running the latest test \").status().unwrap();\n}\n",
	})},
	// A test runs its own binary again, which prints a whole run.
	"nested": {files: crate("", map[string]string{"tests/again.rs": `#[test]
fn runs_itself() {
    if std::env::var("CHILD").is_ok() {
        panic!("in the child");
    }
    let status = std::process::Command::new(std::env::current_exe().unwrap())
        .args(["--exact", "runs_itself"])
        .env("CHILD", "1")
        .stderr(std::process::Stdio::null())
        .status()
        .unwrap();
    assert!(!status.success());
}
`})},
	// A process a test starts prints a failure in libtest's words.
	"lone":     {files: crate("", map[string]string{"tests/lone.rs": "#[test]\nfn says_it_failed() {\n    std::process::Command::new(\"printf\").arg(\"test says_it_failed ... FAILED\\ntest another ... FAILED\\n\").status().unwrap();\n}\n"})},
	"doctests": {files: crate("//! A library.\n\n/// Adds.\n///\n/// ```\n/// assert_eq!(m::add(1, 2), 3);\n/// ```\n///\n/// ```ignore\n/// not run\n/// ```\npub fn add(a: i32, b: i32) -> i32 {\n    a + b\n}\n\n/// Wrong.\n///\n/// ```\n/// println!(\"doc output\");\n/// assert_eq!(m::add(1, 1), 3);\n/// ```\n///\n/// ```compile_fail\n/// let x: u8 = \"no\";\n/// ```\npub fn other() {}\n", nil)},
	"exit0": {files: crate(`#[cfg(test)]
mod tests {
    #[test]
    fn leaves() {
        std::process::exit(0);
    }

    #[test]
    fn would_fail() {
        std::thread::sleep(std::time::Duration::from_secs(2));
        panic!("never reached");
    }
}
`, map[string]string{"tests/it.rs": "#[test]\nfn after() {}\n"})},
	"abort": {files: crate("#[cfg(test)]\nmod tests {\n    #[test]\n    fn aborts() {\n        std::process::abort();\n    }\n}\n",
		map[string]string{"tests/it.rs": "#[test]\nfn after() {}\n"})},
	"harness": {files: map[string]string{
		"Cargo.toml":      manifest("m", "2021", "\n[[test]]\nname = \"custom\"\nharness = false\n"),
		"src/lib.rs":      "#[cfg(test)]\nmod tests {\n    #[test]\n    fn unit() {}\n}\n",
		"tests/custom.rs": "fn main() {\n    println!(\"custom harness: 1 check failed\");\n    std::process::exit(1);\n}\n",
		"tests/later.rs":  "#[test]\nfn later() {}\n",
	}},
	"compile": {files: map[string]string{
		"Cargo.toml":   "[workspace]\nmembers = [\"a\", \"b\"]\nresolver = \"2\"\n",
		"a/Cargo.toml": manifest("p-a", "2021", ""),
		"a/src/lib.rs": "pub fn f() -> i32 {\n    \"text\"\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn t() {}\n}\n",
		"b/Cargo.toml": manifest("p-b", "2021", ""),
		"b/src/lib.rs": "#[cfg(test)]\nmod tests {\n    #[test]\n    fn t() {}\n}\n",
	}},
	"onethread": {files: crate(`use std::io::Write;

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_quiet() {
        write!(std::io::stdout(), "raw text").unwrap();
    }

    #[test]
    fn b_chatty() {
        writeln!(std::io::stdout(), "first line").unwrap();
        writeln!(std::io::stdout(), "second line").unwrap();
    }

    #[test]
    fn c_fails() {
        writeln!(std::io::stdout(), "looks ok").unwrap();
        panic!("but is not");
    }

    #[test]
    fn d_plain() {}
}
`, nil), harness: []string{"--test-threads=1"}},
	"edition2024": {files: map[string]string{
		"Cargo.toml": manifest("m", "2024", ""),
		"src/lib.rs": "/// ```\n/// assert_eq!(m::one(), 1);\n/// ```\n///\n/// ```\n/// assert_eq!(m::one(), 2);\n/// ```\n///\n/// ```compile_fail\n/// let x: u8 = \"no\";\n/// ```\npub fn one() -> i32 {\n    1\n}\n\n/// ```\n/// assert!(m::one() > 0);\n/// ```\npub fn two() {}\n",
	}},
}

// TestGenerateCargo records the cargo test outputs, with the temporary
// directory written as /w.
func TestGenerateCargo(t *testing.T) {
	if os.Getenv("GENERATE_TESTDATA") == "" {
		t.Skip("set GENERATE_TESTDATA to record the cargo test outputs")
	}
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo is not on PATH")
	}
	for name, c := range cargoCases {
		target := filepath.Join("testdata", "cargotest-"+name+".txt")
		if _, err := os.Stat(target); err == nil && os.Getenv("GENERATE_TESTDATA") != "all" {
			continue // keep the recording; GENERATE_TESTDATA=all rewrites it
		}
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c.files {
			p := filepath.Join(dir, k)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"test", "--workspace", "--no-fail-fast"}
		if !c.plain {
			args = append(args, "--message-format", "json-render-diagnostics")
		}
		if len(c.harness) > 0 {
			args = append(append(args, "--"), c.harness...)
		}
		cmd := exec.Command("cargo", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CARGO_NET_OFFLINE=true", "CARGO_TERM_COLOR=never",
			"CARGO_TARGET_DIR="+filepath.Join(dir, "target"), "RUST_BACKTRACE=0")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out // one writer: merged as it was printed
		_ = cmd.Run()                       // a failing run exits non-zero
		recording := strings.ReplaceAll(out.String(), dir, "/w")
		if err := os.WriteFile(target, []byte(recording), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A jsCase is the test files of one project. The runners take the same
// bodies; each gets the imports it needs, and IMPORT is its way to load.
type jsCase struct {
	files map[string]string // by name in test/
	node  map[string]string // instead of files, for node
}

const (
	jsGood      = "test('good',()=>{})\n"
	jsMixedBody = `describe('math > ops',()=>{
  it('adds',()=>{console.log('ok 99 - printed');process.stdout.write('raw no newline')})
  it('fails, "q" <x>',()=>{console.error('to stderr');throw new Error('one is not two')})
  it.skip('sk',()=>{})
  it.todo('td')
  for (const n of [1,2]) it('each '+n,()=>{})
  describe('inner',()=>{ it('deep',()=>{}) })
})
test('top',()=>{})
test('dup',()=>{}); test('dup',()=>{throw new Error('second dup')})
`
)

var jsCases = map[string]jsCase{
	"mixed": {files: map[string]string{"a.test.js": jsMixedBody},
		node: map[string]string{"a.test.js": jsMixedBody + `test('subtests',async t=>{await t.test('sub',()=>{}); await t.test('sub2',async t2=>{await t2.test('leaf',()=>{})})})
test('parent fails',async t=>{await t.test('bad sub',()=>{throw new Error('bad')})})
`}},
	"good":       {files: map[string]string{"good.test.js": jsGood}},
	"import":     {files: map[string]string{"good.test.js": jsGood, "imp.test.js": "IMPORT './nope.js';\ntest('never',()=>{})\n"}},
	"beforeall":  {files: map[string]string{"b.test.js": "describe('db',()=>{ beforeAll(()=>{throw new Error('no db')}); it('one',()=>{}); it('two',()=>{}); it.skip('sk',()=>{}) })\ntest('outside',()=>{})\n"}},
	"topbefore":  {files: map[string]string{"b.test.js": "beforeAll(()=>{throw new Error('top boom')})\ntest('a',()=>{}); test.skip('s',()=>{})\n"}},
	"afterall":   {files: map[string]string{"x.test.js": "describe('d',()=>{ afterAll(()=>{throw new Error('after boom')}); it('one',()=>{}); it.skip('sk',()=>{}) })\ntest('outside',()=>{})\n"}},
	"descthrow":  {files: map[string]string{"x.test.js": "test('a',()=>{})\ndescribe('d',()=>{ throw new Error('collect boom') })\n"}},
	"exit0":      {files: map[string]string{"good.test.js": jsGood, "exit.test.js": "test('one',()=>{}); test('exits',()=>{process.exit(0)}); test('after',()=>{})\n"}},
	"only":       {files: map[string]string{"o.test.js": "describe('d',()=>{ it.only('chosen',()=>{}); it('other',()=>{}); it.skip('sk',()=>{}); it.todo('td') })\ntest('outer',()=>{})\n"}},
	"allskip":    {files: map[string]string{"x.test.js": "test.skip('a',()=>{}); test.todo('b'); describe.skip('s',()=>{ it('c',()=>{}) })\n"}},
	"nestedskip": {files: map[string]string{"x.test.js": "describe.skip('a',()=>{ describe.skip('b',()=>{ it('x',()=>{}) }) })\n"}},
	"desctodo":   {files: map[string]string{"x.test.js": "test('a',()=>{}); describe.todo('later',()=>{ test('b',()=>{}) })\n"}},
	"unhandled":  {files: map[string]string{"u.test.js": "test('good',async()=>{ setTimeout(()=>{throw new Error('late boom')},0); Promise.reject(new Error('floating')) })\ntest('next',async()=>{await new Promise(r=>setTimeout(r,50))})\n"}},
	"nofiles":    {files: map[string]string{}},
	"killed":     {files: map[string]string{"good.test.js": jsGood, "k.test.js": "test('first',()=>{}); test('killed',()=>{process.kill(process.pid,'SIGKILL')}); test('after',()=>{})\n"}},
}

// jsSource is a case's file as a runner takes it.
func jsSource(runner, body string) string {
	imports := ""
	switch runner {
	case "vitest":
		imports = "import {describe,it,test,expect,beforeAll,afterAll} from 'vitest';\n"
	case "node":
		imports = "import {describe,it,test,before as beforeAll,after as afterAll} from 'node:test';\n"
	}
	load := "import "
	if runner == "jest" {
		load = "require("
		body = strings.ReplaceAll(body, "IMPORT './nope.js';", "require('./nope.js');")
	}
	return imports + strings.ReplaceAll(body, "IMPORT ", load)
}

// jsRecordings lists, by case, the runners whose output is recorded. A
// version that reads as one already listed, in that case, is left out: such
// are vitest 3 to 5 where all four agree, and node 24 and 25.
var jsRecordings = map[string]string{
	"mixed":      "vitest2 jest29 jest30 node18 node20 node22",
	"good":       "vitest2 jest29 node18 node20 node22",
	"import":     "vitest2 vitest3 vitest4 jest29 jest30 node18 node20 node22 node24",
	"beforeall":  "vitest2 jest29 jest30 node18 node20 node22",
	"topbefore":  "vitest2 jest29 node18 node20 node22",
	"afterall":   "vitest2 jest29 node18 node20 node22 node24",
	"descthrow":  "vitest2 jest29 node18 node20 node22 node24",
	"exit0":      "vitest2 jest29 node18 node20 node22",
	"only":       "vitest2 jest29 node18 node20 node22",
	"allskip":    "vitest2 jest29 node18 node20 node22",
	"unhandled":  "vitest2 jest29 jest30 node18 node20 node22",
	"desctodo":   "vitest2",
	"nestedskip": "vitest3 vitest5",
	"nofiles":    "vitest2 vitest3 jest29 jest30 node18 node22",
	"killed":     "vitest2 vitest3 vitest5 jest29 node18 node20 node22",
}

// TestGenerateJS records the outputs of vitest, jest and node --test that
// jsRecordings lists, with the temporary directory written as /w. node is
// the one on PATH. vitest
// and jest are those installed in JSTEST_LAB/<runner><major>; nothing is
// installed here, and a runner that is not there is left out.
//
// To make JSTEST_LAB, which needs the network, give each of vitest2,
// vitest3, vitest4, vitest5, jest29 and jest30 a directory with a
// package.json, {"type":"module"} for vitest and {} for jest, and in it run
// npm install --save-dev with vitest@2, jest@29 and so on. Then
//
//	GENERATE_TESTDATA=all JSTEST_LAB=$lab go test -run TestGenerateJS ./reader/
//
// records them all again; with GENERATE_TESTDATA=1, only those missing.
//
// For another major of node, put first on PATH a script named node that
// runs it, with the standard error joined to the standard output, such as
//
//	exec docker run --rm --network none -u "$(id -u):$(id -g)" -v "$PWD:$PWD" -w "$PWD" \
//		-e NO_COLOR=1 node:20-alpine sh -c 'exec node "$@" 2>&1' sh "$@"
func TestGenerateJS(t *testing.T) {
	if os.Getenv("GENERATE_TESTDATA") == "" {
		t.Skip("set GENERATE_TESTDATA to record the outputs of the JavaScript runners")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	version, err := exec.Command(node, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(string(version)), "v"), ".")
	runners := map[string]string{"node" + major: ""}
	if lab := os.Getenv("JSTEST_LAB"); lab != "" {
		for _, r := range []string{"vitest2", "vitest3", "vitest4", "vitest5", "jest29", "jest30"} {
			if _, err := os.Stat(filepath.Join(lab, r, "node_modules")); err == nil {
				runners[r] = filepath.Join(lab, r)
			}
		}
	}
	for runner, installed := range runners {
		kind := strings.TrimRight(runner, "0123456789")
		for name, c := range jsCases {
			if !slices.Contains(strings.Fields(jsRecordings[name]), runner) {
				continue
			}
			target := filepath.Join("testdata", "jstest-"+runner+"-"+name+".txt")
			if _, err := os.Stat(target); err == nil && os.Getenv("GENERATE_TESTDATA") != "all" {
				continue // keep the recording; GENERATE_TESTDATA=all rewrites it
			}
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			files := c.files
			if kind == "node" && c.node != nil {
				files = c.node
			}
			if err := os.Mkdir(filepath.Join(dir, "test"), 0o755); err != nil {
				t.Fatal(err)
			}
			for k, v := range files {
				if err := os.WriteFile(filepath.Join(dir, "test", k), []byte(jsSource(kind, v)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var args []string
			manifest := []byte(`{"type":"module"}`)
			switch kind {
			case "node":
				args = []string{"--test", "--test-reporter=" + JSTestNodeReporter}
			case "vitest":
				args = []string{"node_modules/vitest/vitest.mjs", "run", "--reporter=json", "--outputFile=/dev/stdout"}
			case "jest":
				// To a file, else what jest writes to stderr lands inside
				// a long report.
				args = []string{"node_modules/jest/bin/jest.js", "--json", "--outputFile=/dev/stdout"}
			}
			if installed != "" {
				if manifest, err = os.ReadFile(filepath.Join(installed, "package.json")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(installed, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "package.json"), manifest, 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			cmd := exec.CommandContext(ctx, node, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out // one writer: merged as it was printed
			_ = cmd.Run()                       // a failing run exits non-zero
			cancel()
			recording := strings.ReplaceAll(out.String(), dir, "/w")
			if installed != "" {
				recording = strings.ReplaceAll(recording, installed, "/w")
			}
			if err := os.WriteFile(target, []byte(recording), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
