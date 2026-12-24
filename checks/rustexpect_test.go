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
)

func TestScanRustTests(t *testing.T) {
	tests := []struct {
		name    string
		src     string
		want    []string // names, with " ignored" after the ignored
		dropped int
	}{
		{"plain", "#[test]\nfn a() {}\n#[test]\npub(crate) fn b() -> Result<(), String> { Ok(()) }\n", []string{"a", "b"}, 0},
		{"not tests", "fn a() {}\nstruct S;\nimpl S { #[test] fn m() {} }\ntrait T { fn x(); }\n", nil, 0},
		{"inside a function", "fn outer() {\n    #[test]\n    fn inner() {}\n}\n#[test] fn a() { #[test] fn b() {} }\n", []string{"a"}, 0},
		{"modules", "mod a { use super::*; mod b { #[test] fn t() {} } #[test] fn u() {} }\npub mod c { #[test] fn t() {} }\n", []string{"a::b::t", "a::u", "c::t"}, 0},
		{"async", "#[tokio::test]\nasync fn a() {}\n#[tokio::test(flavor = \"multi_thread\", worker_threads = 2)]\nasync fn b() {}\n#[async_std::test]\nasync fn c() {}\n#[actix_rt::test]\nasync fn d() {}\n#[::tokio::test]\nasync fn e() {}\n", []string{"a", "b", "c", "d", "e"}, 0},
		{"other harnesses", "#[rstest]\nfn a() {}\n#[test_case(1)]\nfn b(x: u8) {}\n#[wasm_bindgen_test]\nfn c() {}\n#[actix_web::test]\nasync fn d() {}\n", nil, 4},
		{"attributes that keep it", "#[test]\n#[ignore]\nfn a() {}\n#[ignore = \"slow\"] #[test] fn b() {}\n#[test] #[should_panic(expected = \"x\")] #[allow(unused)] #[warn(x)] #[deny(x)] #[expect(x)] #[doc = \"d\"] #[inline] #[must_use] fn c() {}\n/// Docs.\n#[test]\n//! odd\nfn d() {}\n", []string{"a ignored", "b ignored", "c", "d"}, 0},
		{"attributes that do not", "#[test] #[cfg(unix)] fn a() {}\n#[cfg_attr(miri, ignore)] #[test] fn b() {}\n#[test] #[serial] fn c() {}\n#[test] #[test] fn d() {}\n#[test(x)] fn e() {}\n#[cfg(feature = \"x\")]\n#[test]\nfn f() {}\n#[test] fn g() {}\n", []string{"g"}, 6},
		{"attributes end with their item", "#[cfg(x)]\nstruct A;\n#[cfg(x)]\nuse a::{b, c};\n#[cfg(x)]\nconst C: [u8; 2] = [1, 2];\n#[cfg(x)]\nfn helper(a: [u8; 2]) {}\n#[cfg(x)]\nm!();\n#[test]\nfn a() {}\n", []string{"a"}, 0},
		{"a module's attribute", "#[cfg(test)]\nmod a { #[test] fn t() {} mod b { #[test] fn u() {} } }\n#[allow(dead_code)] mod c { #[test] fn t() {} }\n#[test] fn d() {}\n", []string{"d"}, 3},
		{"a module's inner attribute", "mod a { #![cfg(unix)] #[test] fn t() {} }\nmod b { #![allow(unused)] #[test] fn t() {} }\n#[test] fn c() {}\n", []string{"b::t", "c"}, 1},
		{"cfg of the file", "#![cfg(feature = \"x\")]\n#[test] fn a() {}\nmod b { #[test] fn c() {} }\n", nil, 2},
		{"cfg_attr of the file", "#![cfg_attr(miri, no_main)]\n#[test] fn a() {}\n", nil, 1},
		{"no_main", "#![no_main]\n#[test] fn a() {}\n", nil, 1},
		{"feature", "#![feature(test)]\n#[test] fn a() {}\n", nil, 1},
		{"test_runner", "#![test_runner(my::run)]\n#[test] fn a() {}\n", nil, 1},
		{"harmless inner attributes", "#!/usr/bin/env cargo\n#![allow(clippy::all)]\n#![deny(warnings)]\n#![recursion_limit = \"256\"]\n//! Docs.\n#[test] fn a() {}\n", []string{"a"}, 0},
		{"macros", "macro_rules! make { ($n:ident) => { #[test] fn $n() {} }; }\nmake!(a);\nmake! { b }\ncfg_if::cfg_if! { if #[cfg(x)] { #[test] fn c() {} } }\nproptest![ #[test] fn d(x in 0..1) {} ];\n#[test] fn e() {}\n", []string{"e"}, 0},
		{"comments", "/* /* */ #[test] fn a() {} */\n// #[test] fn b() {}\n/** #[test] */\n#[test] fn c() {} /**/ /***/\n", []string{"c"}, 0},
		{"strings", "const A: &str = \"\\\" #[test] fn a() {} {\";\nconst B: &str = r#\"\" #[test] fn b() {} }\"#;\nconst C: &[u8] = br\"}\"; const D: &[u8] = b\"}\\\"\"; const E: &CStr = c\"{\"; const F: &CStr = cr##\"\"# {\"##;\n#[test] fn g() { let _ = \"}\"; }\n", []string{"g"}, 0},
		{"characters and lifetimes", "fn f<'a, 'static_>(x: &'a str) -> [char; 9] { 'label: loop { break 'label; } ['{', '}', '\\'', '\"', '\\\\', '\\u{7b}', b'{', b'\\'', 'é'] }\n#[test] fn a() {}\n", []string{"a"}, 0},
		{"raw identifiers", "fn r#mod() {}\n#[test] fn r#match() {}\nmod r#type { #[test] fn a() {} }\n#[test] fn b() {}\n", []string{"b"}, 2},
		{"beyond ASCII", "#[test] fn café() {}\n#[test] fn b() {}\n", []string{"b"}, 1},
		{"a long name", "#[test] fn " + strings.Repeat("a", maxRustTestName+1) + "() {}\n", nil, 1},
		{"const generics and use in a return type", "fn f() -> Foo<{ N }> { x }\nfn g() -> impl Sized + use<'static> { 1 }\n#[test] fn a() {}\n", []string{"a"}, 0},
		{"test imported from elsewhere", "use wasm_bindgen_test::wasm_bindgen_test as test;\n#[test] fn a() {}\n#[tokio::test] async fn b() {}\n", []string{"b"}, 1},
		{"test imported in a list", "use helpers::{check, test};\n#[test] fn a() {}\n", nil, 1},
		{"test imported from tokio", "use tokio::test;\n#[test] async fn a() {}\n", []string{"a"}, 0},
		{"a module called test on a path", "use helpers::test::check;\n#[test] fn a() {}\n", []string{"a"}, 0},
		{"modules in other files", "mod common;\n#[cfg(x)] mod other;\n#[test] fn a() {}\n", []string{"a"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := scanRustTests([]byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, test := range f.tests {
				name := test.name
				if test.ignored {
					name += " ignored"
				}
				got = append(got, name)
			}
			if !slices.Equal(got, tt.want) || f.dropped != tt.dropped {
				t.Fatalf("tests = %q, dropped %d; want %q, %d", got, f.dropped, tt.want, tt.dropped)
			}
			if tt.name == "modules in other files" && !slices.Equal(f.outside, []string{"common", "other"}) {
				t.Fatalf("outside = %q", f.outside)
			}
		})
	}
}

func TestScanRustTestsRefuses(t *testing.T) {
	for name, src := range map[string]string{
		"an unclosed comment": "/* /* */ #[test] fn a() {}",
		"an unclosed string":  "const A: &str = \"x",
		"an unclosed raw":     "r#\"x\"",
		"an unclosed char":    "'\\",
		"two quotes":          "''",
		"an unclosed bracket": "fn a() {",
		"a stray bracket":     "fn a() }",
		"crossed brackets":    "fn a( { ) }",
		"not UTF-8":           "\xff",
	} {
		if _, err := scanRustTests([]byte(src)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// Deep modules are left out, not walked without end.
	deep := strings.Repeat("mod a {", maxRustDepth+5) + "#[test] fn t() {}" + strings.Repeat("}", maxRustDepth+5)
	if f, err := scanRustTests([]byte(deep)); err != nil || len(f.tests) != 0 || f.dropped != 1 {
		t.Errorf("deep = %+v, %v", f, err)
	}
}

func TestParseCargoManifest(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want cargoManifest
	}{
		{"a package", "[package]\nname = \"m\" # it\nversion.workspace = true\nedition = '2021'\n\n[dependencies]\nserde = { version = \"1\", features = [\"a\", \"}\"] }\n[[bin]]\nname = \"other\"\n",
			cargoManifest{hasPackage: true, name: "m"}},
		{"dotted keys", "package.name = 'm'\npackage . \"autotests\" = false\n", cargoManifest{hasPackage: true, name: "m", autotestsOff: true}},
		{"autotests on", "[package]\nname=\"m\"\nautotests=true\r\n", cargoManifest{hasPackage: true, name: "m"}},
		{"test targets", "[package]\nname = \"m\"\n[[ test ]]\nname = \"a\"\n", cargoManifest{hasPackage: true, name: "m", hasTest: true}},
		{"test targets quoted", "[[\"test\"]]\n", cargoManifest{hasTest: true}},
		{"test targets inline", "test = [{ name = \"a\" }]\n", cargoManifest{hasTest: true}},
		{"a workspace", "\uFEFF[workspace]\nmembers = [ # the crates\n  \"a\",\n  'crates/*', # more\n]\nexclude = []\n[workspace.package]\nname = \"not this\"\n",
			cargoManifest{hasWorkspace: true, members: []string{"a", "crates/*"}}},
		{"a workspace in dotted keys", "workspace.members = [\"a\"]\nworkspace.exclude = [\"b\"]\n",
			cargoManifest{hasWorkspace: true, members: []string{"a"}, exclude: []string{"b"}}},
		{"members that are not strings", "[workspace]\nmembers = [1]\nexclude = \"x\"\n",
			cargoManifest{hasWorkspace: true, membersUnread: true, excludeUnread: true}},
		{"inline tables", "package = { name = \"m\" }\nworkspace = {\n  members = [\"a\"], # x\n}\n",
			cargoManifest{hasPackage: true, hasWorkspace: true, packageUnread: true, workspaceUnread: true}},
		{"multi-line strings", "[package]\ndescription = \"\"\"\n[[test]]\nautotests = false \\\"\"\"\n\"\"\"\"\nreadme = '''\n[workspace]\n'''\nname = \"a\\u0062\\x63\\t\"\n",
			cargoManifest{hasPackage: true, name: "abc\t"}},
		{"the old name", "[project]\nname = \"m\"\n", cargoManifest{hasProject: true}},
		{"dates and numbers", "a = 1979-05-27 07:32:00 # d\nb = +1_000\nc = [[1, 2], ['a']]\n", cargoManifest{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCargoManifest([]byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", tt.want) {
				// An empty array and none say the same.
				got.exclude = append([]string(nil), got.exclude...)
				if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", tt.want) {
					t.Fatalf("manifest = %#v\nwant %#v", got, tt.want)
				}
			}
		})
	}
	for _, src := range []string{
		"[package", "[package]]", "name", "name =", "name = \"x", "name = \"x\ny\"", "a = \"\\q\"", "a = \"\\u12\"",
		"a = [1", "a = [\"x\" 2]", "a = {", "a = \"\"\"x", "a = 1 ]", "= 1", "a.= 1", "a = 'x' 'y'", "\xff",
		"a = " + strings.Repeat("[", maxTomlDepth+2) + strings.Repeat("]", maxTomlDepth+2),
	} {
		if _, err := parseCargoManifest([]byte(src)); err == nil {
			t.Errorf("%q was accepted", src)
		}
	}
}

func rustPackage(name, more string) string {
	return "[package]\nname = \"" + name + "\"\n" + more
}

func TestRustExpectedTests(t *testing.T) {
	const one = "#[test]\nfn works() {}\n"
	works := func(ids ...string) []Expected {
		var out []Expected
		for _, id := range ids {
			out = append(out, Expected{Package: id, Tests: []string{"works"}})
		}
		return out
	}
	tests := []struct {
		name      string
		files     map[string]string
		dir       string
		expect    []Expected
		manifests []string
		notes     []string // parts of the notes, in all
	}{
		{
			name: "targets",
			files: map[string]string{
				"Cargo.toml": rustPackage("m", ""), "tests/a.rs": one, "tests/b-c/main.rs": one, "tests/b-c/helper.rs": one,
				"tests/common/mod.rs": one, "tests/.hidden.rs": one, "tests/notes.txt": one, "src/lib.rs": one,
				"tests/s.rs": "#[test]\n#[ignore]\nfn slow() {}\n#[test] fn quick() {}\nmod common;\n#[rstest] fn r() {}\n",
			},
			expect: []Expected{{Package: "m::a", Tests: []string{"works"}}, {Package: "m::b-c", Tests: []string{"works"}},
				{Package: "m::s", Tests: []string{"quick", "slow"}, MaySkip: []string{"slow"}}},
			notes: []string{"unit tests inside source files", "1 tests are not expected", "tests/s.rs: r", "mod common in tests/s.rs"},
		},
		{
			name: "a workspace",
			files: map[string]string{
				"Cargo.toml":  rustPackage("root", "[workspace]\nmembers = [\".\", \"./a\", \"crates/*\", \"x/y\", \"gone\"]\nexclude = [\"crates/out\"]\n"),
				"tests/it.rs": one, "a/Cargo.toml": rustPackage("a", ""), "a/tests/it.rs": one,
				"crates/b/Cargo.toml": rustPackage("b", "workspace = \"../..\"\n"), "crates/b/tests/it.rs": one,
				"crates/out/Cargo.toml": rustPackage("out", ""), "crates/out/tests/it.rs": one,
				"crates/empty/README": "", "crates/.dot/Cargo.toml": rustPackage("dot", ""), "crates/target/Cargo.toml": rustPackage("target", ""),
				"x/y/Cargo.toml": rustPackage("y", ""), "x/y/tests/it.rs": one,
				"dep/Cargo.toml": rustPackage("dep", ""), "dep/tests/it.rs": one,
			},
			expect:    works("a::it", "b::it", "root::it", "y::it"),
			manifests: []string{"a/Cargo.toml", "crates/b/Cargo.toml", "x/y/Cargo.toml"},
			notes:     []string{`"gone" was not found`, "2 directories hold a Cargo.toml", "crates/out"},
		},
		{
			name: "a virtual workspace in a directory",
			dir:  "svc",
			files: map[string]string{
				"svc/Cargo.toml": "[workspace]\nmembers = [\"*\"]\n", "svc/a/Cargo.toml": rustPackage("a", ""), "svc/a/tests/it.rs": one,
				"svc/target/Cargo.toml": rustPackage("t", ""), "svc/target/tests/it.rs": one,
			},
			expect: works("a::it"), manifests: []string{"svc/a/Cargo.toml"},
		},
		{
			name: "packages left out",
			files: map[string]string{
				"Cargo.toml":    "[workspace]\nmembers = [\"a\", \"b\", \"c\", \"d\", \"e\", \"f\"]\n",
				"a/Cargo.toml":  rustPackage("a", "autotests = false\n"),
				"b/Cargo.toml":  rustPackage("b", "[[test]]\nname = \"it\"\n"),
				"c/Cargo.toml":  "[project]\nname = \"c\"\n",
				"d/Cargo.toml":  "package = { name = \"d\" }\n",
				"e/Cargo.toml":  "[package\n",
				"f/Cargo.toml":  "[package]\nname.workspace = true\n",
				"a/tests/it.rs": one, "b/tests/it.rs": one, "c/tests/it.rs": one,
				"d/tests/it.rs": one, "e/tests/it.rs": one, "f/tests/it.rs": one,
			},
			manifests: []string{"a/Cargo.toml", "b/Cargo.toml", "c/Cargo.toml", "d/Cargo.toml", "e/Cargo.toml", "f/Cargo.toml"},
			notes: []string{"is off: no test", "turns autotests off", "[[test]]", "[project]", "inline table", "cannot be read",
				"its package name cannot be read"},
		},
		{
			name:  "members that are not followed",
			files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"a/**\", \"../b\", \"/c\", \"d/[!e]\", \"f/[\"]\n", "a/b/Cargo.toml": rustPackage("b", "")},
			notes: []string{"is off:", "** is not followed", "not a path inside the project", "[! is not followed", "not a pattern"},
		},
		{
			name:  "an exclude that cannot be read",
			files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"a\"]\nexclude = 1\n", "a/Cargo.toml": rustPackage("a", ""), "a/tests/it.rs": one},
			notes: []string{"is off:", "exclude cannot be read"},
		},
		{
			name:   "a file that does not read",
			files:  map[string]string{"Cargo.toml": rustPackage("m", ""), "tests/a.rs": "fn (", "tests/b.rs": one},
			expect: works("m::b"), notes: []string{"the tests of tests/a.rs are not expected"},
		},
		{
			name:  "no tests directory",
			files: map[string]string{"Cargo.toml": rustPackage("m", ""), "src/lib.rs": one},
			notes: []string{"is off: no test", "unit tests inside source files"},
		},
		{name: "a manifest that does not read", files: map[string]string{"Cargo.toml": "["}, notes: []string{"is off: Cargo.toml cannot be read"}},
		{name: "neither", files: map[string]string{"Cargo.toml": ""}, notes: []string{"is off: Cargo.toml has neither"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect, manifests, notes := rustExpectedTests(mapTree(tt.files), tt.dir)
			if fmt.Sprintf("%q", expect) != fmt.Sprintf("%q", tt.expect) {
				t.Errorf("expect = %q\nwant %q", expect, tt.expect)
			}
			if !slices.Equal(manifests, tt.manifests) {
				t.Errorf("manifests = %q, want %q", manifests, tt.manifests)
			}
			all := strings.Join(notes, "\n")
			for _, part := range tt.notes {
				if !strings.Contains(all, part) {
					t.Errorf("notes lack %q:\n%s", part, all)
				}
			}
			off := len(notes) > 0 && strings.HasPrefix(notes[0], "the guard that the person's tests ran is off: ")
			if off != (len(expect) == 0) || !slices.Contains(notes, rustUnitNote) {
				t.Errorf("notes = %q", notes)
			}
		})
	}
}

func TestRustExpectedTestsBounds(t *testing.T) {
	// Too many tests.
	var b strings.Builder
	for i := range maxExpectedNames + 1 {
		fmt.Fprintf(&b, "#[test] fn t%d() {}\n", i)
	}
	files := map[string]string{"Cargo.toml": rustPackage("m", ""), "tests/big.rs": b.String()}
	expect, _, notes := rustExpectedTests(mapTree(files), "")
	if expect != nil || !strings.Contains(notes[0], "too many tests") {
		t.Fatalf("expect = %v, notes = %q", len(expect), notes)
	}
	// Too many test files.
	files = map[string]string{"Cargo.toml": rustPackage("m", "")}
	for i := range maxTestFiles + 1 {
		files[fmt.Sprintf("tests/f%d.rs", i)] = ""
	}
	expect, _, notes = rustExpectedTests(mapTree(files), "")
	if expect != nil || !strings.Contains(notes[0], "too many test files") {
		t.Fatalf("expect = %v, notes = %q", expect, notes)
	}
	// A file over the size bound, and no end of notes.
	files = map[string]string{"Cargo.toml": rustPackage("m", ""), "tests/big.rs": "#[test] fn a() {}\n//" + strings.Repeat("x", maxTestFileBytes)}
	for i := range 3 * maxExpectNotes {
		files[fmt.Sprintf("tests/bad%d.rs", i)] = "("
	}
	expect, _, notes = rustExpectedTests(mapTree(files), "")
	if expect != nil || len(notes) > maxExpectNotes+2 {
		t.Fatalf("expect = %v, %d notes", expect, len(notes))
	}
}

func TestRustExpectedTestsFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"Cargo.toml": rustPackage("m", "[workspace]\nmembers = [\"link\", \"*\"]\n"), "tests/a.rs": "#[test] fn a() {}\n",
		"real/Cargo.toml": rustPackage("real", ""), "elsewhere.rs": "#[test] fn b() {}\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"link": "real", "tests/b.rs": "../elsewhere.rs"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	expect, manifests, notes := rustExpectedTests(os.DirFS(dir), "")
	if len(expect) != 1 || expect[0].Package != "m::a" || !slices.Equal(manifests, []string{"real/Cargo.toml"}) {
		t.Fatalf("expect = %v, manifests = %v, notes = %q", expect, manifests, notes)
	}
}

// TestRustExpectAgreesWithARealRun holds cargo's run of a workspace to the
// list Discover derived: a good run has nothing missing, and a run whose
// source or settings keep tests from running names them.
func TestRustExpectAgreesWithARealRun(t *testing.T) {
	const member = `#[test]
fn works() {
    assert_eq!(%s::one(), 1);
}

mod inner {
    pub mod deeper {
        #[test]
        fn nested() {}
    }

    #[test]
    #[ignore = "slow"]
    fn ignored() {}

    #[test]
    #[should_panic]
    fn panics() {
        panic!("as it should");
    }
}

/* /* a test that is not there */
#[test]
fn in_a_comment() {}
*/

const _TEXT: &str = r#"
#[test]
fn in_a_string() {}
"#;

macro_rules! make {
    ($name:ident) => {
        #[test]
        fn $name() {}
    };
}
make!(made);

mod r#type {
    #[test]
    fn r#match() {}
}

#[cfg(any())]
#[test]
fn configured_out() {}
`
	const lib = "pub fn one() -> i32 {\n    1\n}\n"
	workspace := map[string]string{
		"Cargo.toml":               rustManifest("root-pkg") + "\n[workspace]\nmembers = [\"crates/*\"]\n",
		"src/lib.rs":               lib,
		"tests/it.rs":              fmt.Sprintf(member, "root_pkg"),
		"tests/my-dir/main.rs":     "mod helper;\n\n#[test]\nfn in_a_directory() {\n    helper::go();\n}\n",
		"tests/my-dir/helper.rs":   "pub fn go() {}\n",
		"crates/a/Cargo.toml":      rustManifest("my-a"),
		"crates/a/src/lib.rs":      lib,
		"crates/a/tests/it.rs":     fmt.Sprintf(member, "my_a"),
		"crates/b/Cargo.toml":      rustManifest("b"),
		"crates/b/src/lib.rs":      lib,
		"crates/b/tests/it.rs":     fmt.Sprintf(member, "b"),
		"crates/b/tests/second.rs": "#![allow(unused)]\n\n#[test]\nfn second() {}\n",
	}
	root := cargoTree(t, workspace)
	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %+v, %v", ds, err)
	}
	d := ds[0].Default
	var ids []string
	listed := 0
	for _, e := range d.Expect {
		ids = append(ids, e.Package)
		listed += len(e.Tests)
	}
	if want := []string{"b::it", "b::second", "my-a::it", "root-pkg::it", "root-pkg::my-dir"}; !slices.Equal(ids, want) || listed != 3*4+2 {
		t.Fatalf("expect = %v; notes %q", d.Expect, d.ExpectNotes)
	}
	s, runErr := runCargo(t, root, d)
	if runErr != nil || s.Failed != 0 {
		t.Fatalf("good run: %v, %+v", runErr, s)
	}
	if missing, failed, skipped := Judge(d.Expect, s); missing != nil || failed != nil || skipped != nil {
		t.Fatalf("good run: missing %v, failed %v, skipped %v; ran %+v", missing, failed, skipped, s.Ran)
	}

	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Source the test calls ends its binary, and cargo still succeeds.
	write("crates/a/src/lib.rs", "pub fn one() -> i32 {\n    std::process::exit(0)\n}\n")
	s, runErr = runCargo(t, root, d)
	missing, _, _ := Judge(d.Expect, s)
	if runErr != nil || !slices.Contains(missing, "my-a::it.works") || slices.ContainsFunc(missing, func(m string) bool { return !strings.HasPrefix(m, "my-a::it.") }) {
		t.Fatalf("exit: %v, missing %v; %+v", runErr, missing, s)
	}
	write("crates/a/src/lib.rs", lib)

	if _, err := exec.LookPath("true"); err != nil {
		t.Skip("true is not on PATH")
	}
	write(".cargo/config.toml", "[target.'cfg(all())']\nrunner = \"true\"\n")
	s, runErr = runCargo(t, root, d)
	if missing, _, _ := Judge(d.Expect, s); runErr != nil || len(missing) != listed {
		t.Fatalf("runner: %v, missing %v of %d; %+v", runErr, missing, listed, s)
	}
}

func FuzzScanRustTests(f *testing.F) {
	f.Add([]byte("#![allow(x)]\nmod a { #[test] fn b() { let _ = ('a', r#\"}\"#); } }\n"))
	f.Add([]byte("use a::{b as test};\n#[tokio::test(x)] async fn c<'a>() {}\n/* /* */ */"))
	f.Add([]byte("#[ #[ # ! [ mod fn use r# br#\" '\\"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, _ := scanRustTests(data)
		for _, test := range got.tests {
			if test.name == "" || !printableTestName(test.name) {
				t.Fatalf("%q is not a name to expect", test.name)
			}
		}
	})
}

func FuzzParseCargoManifest(f *testing.F) {
	f.Add([]byte("[package]\nname = \"m\"\nautotests = false\n[[test]]\n"))
	f.Add([]byte("[workspace]\nmembers = [\n 'a', # x\n]\nexclude = []\na = { b = \"\"\"}\"\"\" }\n"))
	f.Add([]byte("a.\"b\".c = \"\\U0001F600\""))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := parseCargoManifest(data)
		if len(m.members) > maxTomlStrings || len(m.exclude) > maxTomlStrings {
			t.Fatalf("%d members", len(m.members))
		}
		// The lister takes any manifest without failing.
		if err == nil {
			rustExpectedTests(fstest.MapFS{"Cargo.toml": &fstest.MapFile{Data: data}}, "")
		}
	})
}
