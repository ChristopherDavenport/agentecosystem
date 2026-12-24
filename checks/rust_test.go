package checks

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

func TestRustExtrasRemoveManifestsAndEnv(t *testing.T) {
	settings := func(dir string) []string {
		return []string{dir + ".cargo/config.toml", dir + ".cargo/config", dir + "rust-toolchain.toml", dir + "rust-toolchain"}
	}
	tests := []struct {
		name              string
		files             []string
		dir               string
		remove, manifests []string
		note              string
	}{
		{
			"all absent", []string{"Cargo.toml"}, "",
			settings(""),
			[]string{"Cargo.toml", "Cargo.lock"}, "",
		},
		{
			"some present", []string{"Cargo.toml", ".cargo/config.toml", "rust-toolchain"}, "",
			[]string{".cargo/config", "rust-toolchain.toml"},
			[]string{"Cargo.toml", "Cargo.lock", ".cargo/config.toml", "rust-toolchain"}, "",
		},
		{
			// Cargo and rustup read the settings of every directory above.
			"in a directory", []string{"svc/a/Cargo.toml", ".cargo/config", "svc/rust-toolchain.toml"}, "svc/a",
			slices.Concat(settings("svc/a/"),
				[]string{"svc/.cargo/config.toml", "svc/.cargo/config", "svc/rust-toolchain"},
				[]string{".cargo/config.toml", "rust-toolchain.toml", "rust-toolchain"}),
			[]string{"svc/a/Cargo.toml", "svc/a/Cargo.lock", "svc/rust-toolchain.toml", ".cargo/config"}, "",
		},
		{
			"a directory the grammar cannot name", []string{"has[glob]/Cargo.toml"}, "has[glob]",
			settings(""),
			[]string{"has[glob]/Cargo.toml", "has[glob]/Cargo.lock"}, "cannot be kept out of has[glob]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, _, err := Discover(context.Background(), tree(tt.files...), Options{Enabled: []string{"rust"}})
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
			notes := strings.Join(ds[0].Notes, "\n")
			if (tt.note == "") == strings.Contains(notes, "cannot be kept out") || !strings.Contains(notes, tt.note) {
				t.Errorf("notes = %q, want %q", notes, tt.note)
			}
			if err := d.Plan.Check(); err != nil {
				t.Error(err)
			}
			run := d.Plan.Run[0]
			if run.Dir != tt.dir || !maps.Equal(run.Env, map[string]string{
				"CARGO_TERM_COLOR": "never", "CARGO_TERM_QUIET": "false", "CARGO_TERM_VERBOSE": "false",
				"CARGO_TERM_PROGRESS_WHEN": "never", "RUST_TEST_NOCAPTURE": "0",
			}) {
				t.Errorf("run = %+v", run)
			}
			if len(d.Expect) != 0 || len(d.ExpectNotes) == 0 || !strings.HasPrefix(d.ExpectNotes[0], "the guard that the person's tests ran is off: ") {
				t.Errorf("expect = %v, notes = %v", d.Expect, d.ExpectNotes)
			}
		})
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
// reads the merged output with the check's reader. The target directory is
// the project's to set, not this process's.
func runCargo(t *testing.T, root string, d Default) (reader.Summary, error) {
	t.Helper()
	run := d.Plan.Run[0]
	cmd := exec.Command(run.Argv[0], run.Argv[1:]...)
	cmd.Dir = filepath.Join(root, run.Dir)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "CARGO_TARGET_DIR=") })
	cmd.Env = append(cmd.Env, "CARGO_NET_OFFLINE=true")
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
