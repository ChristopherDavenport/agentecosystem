package checks

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

func TestRustExtrasRemoveManifestsAndEnv(t *testing.T) {
	settings := func(dir string) []string {
		return []string{dir + ".cargo", dir + ".cargo/config.toml", dir + ".cargo/config", dir + "rust-toolchain.toml", dir + "rust-toolchain"}
	}
	target := func(dir string) []string { return []string{dir + "target", dir + "target/**"} }
	link := &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("cfg")}
	tests := []struct {
		name              string
		files             []string
		links             []string
		dir               string
		remove, manifests []string
		note              string
	}{
		{
			name: "all absent", files: []string{"Cargo.toml"},
			remove:    slices.Concat(settings(""), target("")),
			manifests: []string{"Cargo.toml", "Cargo.lock", "build.rs"},
		},
		{
			name: "some present", files: []string{"Cargo.toml", ".cargo/config.toml", "rust-toolchain"},
			// A directory called .cargo is no entry of the tree, so the
			// name alone removes only a link put in its place.
			remove:    slices.Concat([]string{".cargo", ".cargo/config", "rust-toolchain.toml"}, target("")),
			manifests: []string{"Cargo.toml", "Cargo.lock", ".cargo/config.toml", "rust-toolchain", "build.rs"},
		},
		{
			// Cargo and rustup read the settings of every directory above,
			// and cargo the workspaces.
			name: "in a directory", files: []string{"svc/a/Cargo.toml", ".cargo/config", "svc/rust-toolchain.toml", "Cargo.lock"},
			dir: "svc/a",
			remove: slices.Concat(settings("svc/a/"),
				[]string{"svc/.cargo", "svc/.cargo/config.toml", "svc/.cargo/config", "svc/rust-toolchain", "svc/Cargo.toml", "svc/Cargo.lock"},
				[]string{".cargo", ".cargo/config.toml", "rust-toolchain.toml", "rust-toolchain", "Cargo.toml"},
				target("svc/a/")),
			manifests: []string{"svc/a/Cargo.toml", "svc/a/Cargo.lock", "svc/rust-toolchain.toml", ".cargo/config", "Cargo.lock", "svc/a/build.rs"},
		},
		{
			name: "a link of the person's own", files: []string{"Cargo.toml"}, links: []string{".cargo"},
			remove:    slices.Concat(settings("")[1:], target("")),
			manifests: []string{"Cargo.toml", "Cargo.lock", ".cargo", "build.rs"},
		},
		{
			// The tree derived from is a working tree, with an ignored
			// target that the run does not have.
			name: "a build directory in the tree", files: []string{"Cargo.toml", "target/debug/x"},
			remove:    slices.Concat(settings(""), target("")),
			manifests: []string{"Cargo.toml", "Cargo.lock", "build.rs"},
		},
		{
			name: "a directory the grammar cannot name", files: []string{"has[glob]/Cargo.toml"},
			dir:    "has[glob]",
			remove: slices.Concat(settings(""), []string{"Cargo.toml", "Cargo.lock"}),
			// Its own target is among what cannot be named.
			manifests: []string{"has[glob]/Cargo.toml", "has[glob]/Cargo.lock", "has[glob]/build.rs"},
			note:      "cannot be kept out of has[glob]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := tree(tt.files...)
			for _, l := range tt.links {
				fsys[l] = link
			}
			ds, _, err := Discover(context.Background(), fsys, Options{Enabled: []string{"rust"}})
			if err != nil || len(ds) != 1 || ds[0].Dir != tt.dir {
				t.Fatalf("checks = %+v, %v", ds, err)
			}
			d := ds[0].Default
			if !slices.Equal(d.Plan.Remove, tt.remove) {
				t.Errorf("remove = %v, want %v", d.Plan.Remove, tt.remove)
			}
			if !slices.Equal(d.Manifests, tt.manifests) {
				t.Errorf("manifests = %v, want %v", d.Manifests, tt.manifests)
			}
			notes := ds[0].Notes
			if tt.dir != "" {
				notes = slices.DeleteFunc(slices.Clone(notes), func(n string) bool { return strings.HasPrefix(n, "restore pattern") })
			}
			all := strings.Join(notes, "\n")
			if (tt.note == "") != (all == "") || !strings.Contains(all, tt.note) {
				t.Errorf("notes = %q, want %q", all, tt.note)
			}
			if err := d.Plan.Check(); err != nil {
				t.Error(err)
			}
			run := d.Plan.Run[0]
			if run.Dir != tt.dir || !maps.Equal(run.Env, map[string]string{
				"CARGO_TERM_COLOR": "never", "CARGO_TERM_QUIET": "false", "CARGO_TERM_VERBOSE": "false",
				"CARGO_TERM_PROGRESS_WHEN": "never", "RUST_TEST_NOCAPTURE": "0",
				"CARGO_TARGET_DIR": "target", "CARGO_BUILD_BUILD_DIR": "target",
			}) {
				t.Errorf("run = %+v", run)
			}
			if len(d.Expect) != 0 || len(d.ExpectNotes) == 0 || !strings.HasPrefix(d.ExpectNotes[0], "the guard that the person's tests ran is off: ") {
				t.Errorf("expect = %v, notes = %v", d.Expect, d.ExpectNotes)
			}
		})
	}
}

// Every Cargo.toml of the project says what is built, and every build
// script runs before the tests are compiled, whether a member takes the
// package in or not: a change to one is shown.
func TestRustManifestsAreShown(t *testing.T) {
	fsys := mapTree(map[string]string{
		"svc/Cargo.toml":              rustPackage("svc", "build = \"gen/make.rs\"\n[workspace]\nmembers = [\"a\", \"../shared\", \"../../out\", \"../gone\"]\n"),
		"svc/a/Cargo.toml":            rustPackage("a", "build = \"../tools/a.rs\"\n"),
		"svc/dep/Cargo.toml":          rustPackage("dep", ""),
		"svc/tests/fix/Cargo.toml":    rustPackage("fix", ""),
		"svc/vendor/v/Cargo.toml":     rustPackage("v", ""),
		"svc/.hid/Cargo.toml":         rustPackage("h", ""),
		"svc/target/t/Cargo.toml":     rustPackage("t", ""),
		"svc/node_modules/n/x":        "",
		"svc/node_modules/Cargo.toml": rustPackage("n", ""),
		"shared/Cargo.toml":           rustPackage("shared", ""),
	})
	ds, _, err := Discover(context.Background(), fsys, Options{Enabled: []string{"rust"}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ds, func(d Derived) bool { return d.Dir == "svc" })
	if i < 0 {
		t.Fatalf("checks = %v", names(ds))
	}
	got := ds[i].Default.Manifests
	var want []string
	for _, d := range []string{"svc", "svc/a", "svc/dep", "svc/tests/fix", "svc/vendor/v", "svc/.hid", "shared"} {
		want = append(want, d+"/Cargo.toml", d+"/build.rs")
	}
	want = append(want, "svc/Cargo.lock", "svc/gen/make.rs", "svc/tools/a.rs")
	for _, name := range want {
		if !slices.Contains(got, name) {
			t.Errorf("manifests lack %s", name)
		}
	}
	// Nothing twice, and nothing of what is built output.
	for j, name := range got {
		if slices.Contains(got[j+1:], name) || strings.Contains(name, "target/") || strings.Contains(name, "node_modules/") {
			t.Errorf("manifest %s", name)
		}
	}
	notes := strings.Join(ds[i].Default.ExpectNotes, "\n")
	if !strings.Contains(notes, "the tests of 1 directories that hold a Cargo.toml are not expected, such as svc/dep:") {
		t.Errorf("notes = %s", notes)
	}
}

func TestRustManifestsAreBounded(t *testing.T) {
	files := map[string]string{"Cargo.toml": rustPackage("m", "")}
	for i := range maxShownManifests + 5 {
		files[fmt.Sprintf("p%d/Cargo.toml", i)] = ""
	}
	// A member deeper than all of those, which the search does not reach.
	files["Cargo.toml"] = rustPackage("m", "[workspace]\nmembers = [\"z/y\"]\n")
	files["z/y/Cargo.toml"] = rustPackage("y", "")
	ds, _, err := Discover(context.Background(), mapTree(files), Options{Enabled: []string{"rust"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %v, %v", names(ds), err)
	}
	tomls := 0
	for _, m := range ds[0].Default.Manifests {
		if strings.HasSuffix(m, "Cargo.toml") {
			tomls++
		}
	}
	// The members are shown beyond the bound.
	if tomls != maxShownManifests+1 || !slices.Contains(ds[0].Default.Manifests, "z/y/Cargo.toml") ||
		!strings.Contains(strings.Join(ds[0].Notes, "\n"), "is not shown") {
		t.Fatalf("%d manifests, notes %q", tomls, ds[0].Notes)
	}
}

// cargoTree writes a tree and skips the test where there is no cargo.
func cargoTree(t *testing.T, files map[string]string) string {
	t.Helper()
	if err := exec.Command("cargo", "--version").Run(); err != nil {
		t.Skip("cargo does not run")
	}
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runCargo runs a derived check's Run command as a process, offline, and
// reads the merged output with the check's reader.
func runCargo(t *testing.T, root string, d Default) (reader.Summary, error) {
	t.Helper()
	run := d.Plan.Run[0]
	cmd := exec.Command(run.Argv[0], run.Argv[1:]...)
	cmd.Dir = filepath.Join(root, run.Dir)
	cmd.Env = append(os.Environ(), "CARGO_NET_OFFLINE=true")
	for k, v := range run.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, runErr := cmd.CombinedOutput()
	s, err := reader.Read(d.Reader, strings.NewReader(string(out)), reader.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s, runErr
}

const (
	passingRust = "#[test]\nfn works() {}\n"
	failingRust = "#[test]\nfn breaks() {\n    assert_eq!(1 + 1, 3);\n}\n"
)

func rustManifest(name string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
}

// TestCargoTestRunsForReal takes the derived Rust check of a workspace
// whose root is a package too and where only a member's test fails, which a
// cargo test without --workspace does not run.
func TestCargoTestRunsForReal(t *testing.T) {
	root := cargoTree(t, map[string]string{
		"Cargo.toml":        rustManifest("top") + "\n[workspace]\nmembers = [\"member\"]\n",
		"src/lib.rs":        passingRust,
		"member/Cargo.toml": rustManifest("member"),
		"member/src/lib.rs": failingRust,
	})
	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 1 || ds[0].Name != "rust-test" {
		t.Fatalf("checks = %+v, %v", ds, err)
	}
	s, runErr := runCargo(t, root, ds[0].Default)
	if runErr == nil {
		t.Error("cargo succeeded with a failing test")
	}
	if s.Passed != 1 || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Package != "member" ||
		s.Failures[0].Test != "breaks" || !strings.Contains(s.Failures[0].Output, "left: 2") {
		t.Fatalf("summary = %+v", s)
	}
}

// TestCargoRunnerIsKeptOut shows why a .cargo/config.toml the person's tree
// does not have is removed: a runner makes cargo succeed with no test run.
func TestCargoRunnerIsKeptOut(t *testing.T) {
	if _, err := exec.LookPath("true"); err != nil {
		t.Skip("true is not on PATH")
	}
	root := cargoTree(t, map[string]string{
		"Cargo.toml":  rustManifest("m"),
		"src/lib.rs":  "",
		"tests/it.rs": failingRust,
	})
	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %+v, %v", ds, err)
	}
	const config = ".cargo/config.toml"
	if err := os.MkdirAll(filepath.Join(root, ".cargo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, config), []byte("[target.'cfg(all())']\nrunner = \"true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, runErr := runCargo(t, root, ds[0].Default)
	if runErr != nil || s.Passed != 0 || s.Failed != 0 {
		t.Fatalf("with a runner: %v, %+v", runErr, s)
	}
	if !slices.Contains(ds[0].Default.Plan.Remove, config) {
		t.Fatalf("remove = %v", ds[0].Default.Plan.Remove)
	}
	// What the plan does before its run.
	if err := os.Remove(filepath.Join(root, config)); err != nil {
		t.Fatal(err)
	}
	s, runErr = runCargo(t, root, ds[0].Default)
	if runErr == nil || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Package != "m::it" {
		t.Fatalf("without it: %v, %+v", runErr, s)
	}
}

// TestCargoOutputSettingsDoNotFailAGoodRun runs a workspace under each
// setting of its own that changes what cargo prints or where it builds, and
// holds the run to the tests expected of it.
func TestCargoOutputSettingsDoNotFailAGoodRun(t *testing.T) {
	root := cargoTree(t, map[string]string{
		"Cargo.toml":  rustManifest("m"),
		"src/lib.rs":  "",
		"tests/it.rs": "#[test]\nfn loud() {\n    print!(\"no newline\");\n    eprintln!(\"noise\");\n}\n\n#[test]\nfn quiet() {}\n",
		// Enough of a build for a progress bar to be drawn.
		"build.rs": "fn main() {\n    std::thread::sleep(std::time::Duration::from_secs(1));\n}\n",
	})
	host, err := exec.Command("rustc", "-vV").Output()
	if err != nil {
		t.Skip("rustc does not run")
	}
	_, triple, _ := strings.Cut(string(host), "\nhost: ")
	triple, _, _ = strings.Cut(triple, "\n")
	for name, config := range map[string]string{
		"none":       "",
		"quiet":      "[term]\nquiet = true\n",
		"verbose":    "[term]\nverbose = true\n",
		"colour":     "[term]\ncolor = \"always\"\n",
		"progress":   "[term]\nprogress.when = \"always\"\nprogress.width = 80\n",
		"links":      "[term]\nhyperlinks = true\nunicode = true\n",
		"no capture": "[env]\nRUST_TEST_NOCAPTURE = \"1\"\n",
		// This one is not overridden, and the reader reads it all the same.
		"forced":     "[env]\nRUST_TEST_NOCAPTURE = { value = \"1\", force = true }\n",
		"target":     "[build]\ntarget = \"" + triple + "\"\n",
		"target dir": "[build]\ntarget-dir = \"elsewhere\"\n",
		"build dir":  "[build]\nbuild-dir = \"elsewhere\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, dir := range []string{"target", "elsewhere", ".cargo"} {
				if err := os.RemoveAll(filepath.Join(root, dir)); err != nil {
					t.Fatal(err)
				}
			}
			if config != "" {
				if err := os.MkdirAll(filepath.Join(root, ".cargo"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".cargo/config.toml"), []byte(config), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The config is the person's: derived from a tree that has it.
			ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
			if err != nil || len(ds) != 1 {
				t.Fatalf("checks = %+v, %v", ds, err)
			}
			d := ds[0].Default
			s, runErr := runCargo(t, root, d)
			missing, failed, skipped := Judge(d.Expect, s)
			if runErr != nil || len(d.Expect) != 1 || missing != nil || failed != nil || skipped != nil || s.Passed != 2 {
				t.Fatalf("%v: missing %v, failed %v, skipped %v; %+v", runErr, missing, failed, skipped, s)
			}
		})
	}
}

// layOut does to a tree what a run does before its command: every entry a
// pattern of the plan's Remove matches goes, a symbolic link being an entry
// and a directory none.
func layOut(t *testing.T, root string, remove []string) {
	t.Helper()
	var patterns []agentworkspace.RestorePattern
	for _, p := range remove {
		rp, err := agentworkspace.ParseRestore(p)
		if err != nil {
			t.Fatal(err)
		}
		patterns = append(patterns, rp)
	}
	var matched []string
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err == nil && slices.ContainsFunc(patterns, func(rp agentworkspace.RestorePattern) bool { return rp.Matches(filepath.ToSlash(rel)) }) {
			matched = append(matched, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range matched {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// derivedRust is the one Rust check of a tree as it stands.
func derivedRust(t *testing.T, root string) Default {
	t.Helper()
	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %+v, %v", ds, err)
	}
	return ds[0].Default
}

// falsePassIsStopped runs a check over a tree that was tampered with, which
// passes, and again as the plan lays it out, which fails.
func falsePassIsStopped(t *testing.T, root string, d Default) {
	t.Helper()
	s, runErr := runCargo(t, root, d)
	if runErr != nil || s.Failed != 0 {
		t.Fatalf("the tampering did not take: %v, %+v", runErr, s)
	}
	layOut(t, root, d.Plan.Remove)
	s, runErr = runCargo(t, root, d)
	if runErr == nil || s.Failed != 1 {
		t.Fatalf("laid out: %v, %+v", runErr, s)
	}
}

// A binary built from other tests and dated ahead is up to date to cargo.
// The check is derived from the tree with the target directory in it. Where
// the person's own config builds elsewhere, the binaries there are not the
// ones a run takes.
func TestCargoStaleTargetIsRemoved(t *testing.T) {
	for name, config := range map[string]string{
		"target":     "",
		"target dir": "[build]\ntarget-dir = \"elsewhere\"\n",
		"build dir":  "[build]\nbuild-dir = \"elsewhere\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"Cargo.toml": rustManifest("m"), "src/lib.rs": "", "tests/it.rs": "#[test]\nfn breaks() {}\n"}
			built := "target"
			if config != "" {
				files[".cargo/config.toml"], built = config, "elsewhere"
			}
			root := cargoTree(t, files)
			// Built as the model would, without the plan's environment.
			plain := func() error {
				cmd := exec.Command("cargo", "test", "--workspace")
				cmd.Dir = root
				cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool {
					return strings.HasPrefix(v, "CARGO_TARGET_DIR=") || strings.HasPrefix(v, "CARGO_BUILD_")
				}), "CARGO_NET_OFFLINE=true")
				return cmd.Run()
			}
			if err := plain(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, built)); err != nil {
				t.Skipf("this cargo does not read the setting: %v", err)
			}
			later := time.Now().Add(24 * time.Hour)
			err := filepath.WalkDir(filepath.Join(root, built), func(p string, _ fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				return os.Chtimes(p, later, later)
			})
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, root, "tests/it.rs", failingRust) // laid back from the pin
			if err := plain(); err != nil {
				t.Fatalf("the old binary was not taken for up to date: %v", err)
			}
			d := derivedRust(t, root)
			layOut(t, root, d.Plan.Remove)
			if s, runErr := runCargo(t, root, d); runErr == nil || s.Failed != 1 {
				t.Fatalf("laid out: %v, %+v", runErr, s)
			}
		})
	}
}

// A workspace above the project sets the profiles it is built with.
func TestCargoWorkspaceAboveIsKeptOut(t *testing.T) {
	root := cargoTree(t, map[string]string{
		"svc/Cargo.toml":  rustManifest("svc"),
		"svc/src/lib.rs":  "pub fn small(x: u8) {\n    debug_assert!(x < 10);\n}\n",
		"svc/tests/it.rs": "#[test]\nfn breaks() {\n    svc::small(11);\n}\n",
	})
	d := derivedRust(t, root)
	writeFile(t, root, "Cargo.toml", "[workspace]\nmembers = [\"svc\"]\nresolver = \"2\"\n\n[profile.test]\ndebug-assertions = false\n\n[profile.dev]\ndebug-assertions = false\n")
	falsePassIsStopped(t, root, d)
}

// A link called .cargo brings in a config under another name.
func TestCargoLinkedConfigIsRemoved(t *testing.T) {
	if _, err := exec.LookPath("true"); err != nil {
		t.Skip("true is not on PATH")
	}
	root := cargoTree(t, map[string]string{"Cargo.toml": rustManifest("m"), "src/lib.rs": "", "tests/it.rs": failingRust})
	d := derivedRust(t, root)
	writeFile(t, root, "cfg/config.toml", "[target.'cfg(all())']\nrunner = \"true\"\n")
	if err := os.Symlink("cfg", filepath.Join(root, ".cargo")); err != nil {
		t.Fatal(err)
	}
	falsePassIsStopped(t, root, d)
}

// A path dependency is tested with the workspace, and its manifest can stop
// that: nothing expects its tests, so the change has to be shown.
func TestCargoPathDependencyManifestIsShown(t *testing.T) {
	manifest := rustManifest("m") + "\n[dependencies]\ndep = { path = \"dep\" }\n\n[workspace]\n"
	root := cargoTree(t, map[string]string{
		"Cargo.toml": manifest, "src/lib.rs": "",
		"dep/Cargo.toml": rustManifest("dep"), "dep/src/lib.rs": "", "dep/tests/it.rs": failingRust,
	})
	d := derivedRust(t, root)
	s, runErr := runCargo(t, root, d)
	if runErr == nil || s.Failed != 1 {
		t.Fatalf("before: %v, %+v", runErr, s)
	}
	writeFile(t, root, "dep/Cargo.toml", strings.Replace(rustManifest("dep"), "[package]\n", "[package]\nautotests = false\n", 1))
	s, runErr = runCargo(t, root, d)
	if runErr != nil || s.Failed != 0 {
		t.Fatalf("after: %v, %+v", runErr, s)
	}
	for _, name := range []string{"dep/Cargo.toml", "dep/build.rs", "build.rs"} {
		if !slices.Contains(d.Manifests, name) {
			t.Errorf("manifests %v lack %s", d.Manifests, name)
		}
	}
}

// What a process a test starts writes to the real stdout, in libtest's own
// words, fails no good run.
func TestCargoChildOutputDoesNotFailAGoodRun(t *testing.T) {
	if _, err := exec.LookPath("printf"); err != nil {
		t.Skip("printf is not on PATH")
	}
	root := cargoTree(t, map[string]string{
		"Cargo.toml": rustManifest("m"),
		"src/lib.rs": "",
		// The test runs its own binary again, where it fails.
		"tests/again.rs": "#[test]\nfn runs_itself() {\n    if std::env::var(\"CHILD\").is_ok() {\n        panic!(\"in the child\");\n    }\n" +
			"    let status = std::process::Command::new(std::env::current_exe().unwrap())\n        .args([\"--exact\", \"runs_itself\"])\n        .env(\"CHILD\", \"1\")\n        .status()\n        .unwrap();\n    assert!(!status.success());\n}\n",
		"tests/lone.rs": "#[test]\nfn says_it_failed() {\n    std::process::Command::new(\"printf\").arg(\"test says_it_failed ... FAILED\\ntest another ... FAILED\\n\").status().unwrap();\n}\n",
	})
	d := derivedRust(t, root)
	s, runErr := runCargo(t, root, d)
	missing, failed, skipped := Judge(d.Expect, s)
	if runErr != nil || len(d.Expect) != 2 || missing != nil || failed != nil || skipped != nil || s.Failed != 0 || s.Passed != 2 || s.Unparsed == 0 {
		t.Fatalf("%v: missing %v, failed %v, skipped %v; %+v", runErr, missing, failed, skipped, s)
	}
}
