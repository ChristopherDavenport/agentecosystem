// Package checks knows, for each ecosystem, the check a project of it
// should get without anyone writing a plan: the commands that build and
// run its tests, which files are the person's tests (laid back from the
// commit the session started at, so the person's tests judge the model's
// source), and which reader makes sense of the output.
//
// [Shipped] is the table by ecosystem; [Discover] finds the projects of a
// tree by their marker files and returns one [Derived] check for each,
// named, with its paths made relative to the project directory. Nothing
// here runs a command; running is the caller's, through an agentworkspace
// PlanRunner, and reading the output is package reader's.
package checks

import (
	"github.com/ChristopherDavenport/agentworkspace"
)

// A Default is the check an ecosystem has for one kind of work. Its Plan's
// commands and Dir are relative to the project's directory, which for a
// Default is the root; Discover moves them to the directory a project is
// in.
type Default struct {
	// Kind says what the check does: "test", "vet".
	Kind string `json:"kind"`
	// Description is one line, at most 200 bytes, for whoever reads the
	// list of checks.
	Description string `json:"description"`
	// Plan is what a PlanRunner runs. Its Restore holds Tests.
	Plan agentworkspace.Plan `json:"plan"`
	// Reader names the reader (package reader) for the run's output.
	Reader string `json:"reader"`
	// Tests are the restore patterns that are the person's tests, also in
	// Plan.Restore. A tree that may not change them is protected by them.
	Tests []string `json:"tests,omitempty"`
	// Manifests are files that stay writable but whose change a caller
	// must put in front of the reader, because a changed one can change
	// what the run builds against (for Go, go.mod and go.sum) or how it
	// runs. Paths are relative to the project directory; in a [Derived]
	// check they are relative to the tree's root.
	Manifests []string `json:"manifests,omitempty"`
	// Setup are commands a place that was made for the check runs before
	// Plan's build step, such as the install of a Node project from its
	// lockfile. Their Dir is as Plan's. They are not in Plan.Build because a
	// caller may run a plan in the person's own directory, build step and
	// all, and there they would delete what is installed (npm ci removes
	// node_modules first): a caller that runs a plan in place must not run
	// them. A caller that does not know Setup has a check that fails, not one
	// that deletes.
	Setup []agentworkspace.PlanCommand `json:"setup,omitempty"`
	// Unproven are reasons why a pass of the check is not definitive,
	// whatever ran: tests that are not run, or only an exit status to judge
	// by. They hold untrusted project text.
	Unproven []string `json:"unproven,omitempty"`
	// Expect are the tests the person's test files declare, set by
	// Discover for ecosystems that can list them (Go, Rust), so a caller can
	// hold a run to it with Judge. Empty means no guard, and ExpectNotes
	// says why when it should have one.
	Expect []Expected `json:"expect,omitempty"`
	// ExpectNotes say what the list leaves out or why it is off.
	ExpectNotes []string `json:"expectNotes,omitempty"`
	// Tested says whether this repository's tests run the check for
	// real. The others are the ecosystems' usual commands, unrun here.
	Tested bool `json:"tested"`
}

func cmd(dir string, argv ...string) agentworkspace.PlanCommand {
	return agentworkspace.PlanCommand{Argv: argv, Dir: dir}
}

// goCmd is a go command that runs with the Go version its project asks for
// and with no flags from outside the plan:
//
//   - GOTOOLCHAIN=auto: the installed go, unless the go or toolchain line
//     of the project's go.mod (or go.work) asks for a newer one, which go
//     then takes from the module cache, or fetches where GOPROXY allows.
//     It never goes below the installed go, and what it takes is a release
//     checked against the checksum database. A place that sets GOSUMDB=off
//     has go refuse even a cached toolchain, so there only the installed
//     go runs.
//   - GOFLAGS empty: a flag set in the place's environment (such as
//     -mod=mod, which lets go test rewrite go.mod and go.sum) does not
//     reach the run. The ecosystem sets no GOFLAGS for a run; its
//     -modcacherw belongs to the fetch step alone.
//   - GOENV=off: no user config file (go env -w) is read.
//
// GOPROXY=off, GOSUMDB=off, GOMODCACHE and GOCACHE are the ecosystem's
// (agentworkspace's ecosystems.json) and are not set here, so the plan
// does not undo them.
func goCmd(argv ...string) agentworkspace.PlanCommand {
	c := cmd("", argv...)
	c.Env = map[string]string{"GOTOOLCHAIN": "auto", "GOFLAGS": "", "GOENV": "off"}
	return c
}

// cargoTestCmd is the cargo test of a whole workspace, printed as package
// reader reads it:
//
//   - --workspace: without it a root that is both a package and a workspace
//     runs the root package's tests alone.
//   - --no-fail-fast: every test binary runs, not only those up to the
//     first that fails.
//   - --message-format json-render-diagnostics: cargo says which package
//     and target each executable is, which the paths it prints do not, and
//     still prints compile errors as text.
//   - CARGO_TERM_COLOR=never: no colour codes, whatever the project or the
//     place sets.
//
// The rest keep the person's own output settings (.cargo/config.toml, or
// the place's environment) from failing a good run, by changing what the
// reader reads:
//
//   - CARGO_TERM_QUIET=false: quiet drops the headers and has libtest print
//     dots for names.
//   - CARGO_TERM_VERBOSE=false: verbose prints another "Running" line.
//   - CARGO_TERM_PROGRESS_WHEN=never: a progress bar shares the line of the
//     message printed after it, which is then lost.
//   - RUST_TEST_NOCAPTURE=0: what tests print stays out of the result
//     lines.
//
// A config [env] entry with force = true is not overridden by these, and
// --config cannot do it for an entry written either way.
//
// RUSTFLAGS is not set: an empty one would undo a project's own rustflags.
// --locked is not given: it fails a library that does not commit its
// Cargo.lock. The offline settings are the ecosystem's (CARGO_NET_OFFLINE in
// agentworkspace's ecosystems.json) and are not repeated here.
//
// CARGO_TARGET_DIR and CARGO_BUILD_BUILD_DIR are the project's own target,
// cargo's default, whatever a config or the place says: that is the
// directory a run is made without (rustExtras), and old test binaries in
// another one would be run in place of the person's tests.
func cargoTestCmd() agentworkspace.PlanCommand {
	c := cmd("", "cargo", "test", "--workspace", "--no-fail-fast", "--message-format", "json-render-diagnostics")
	c.Env = map[string]string{
		"CARGO_TERM_COLOR":         "never",
		"CARGO_TERM_QUIET":         "false",
		"CARGO_TERM_VERBOSE":       "false",
		"CARGO_TERM_PROGRESS_WHEN": "never",
		"RUST_TEST_NOCAPTURE":      "0",
		"CARGO_TARGET_DIR":         "target",
		"CARGO_BUILD_BUILD_DIR":    "target",
	}
	return c
}

// Shipped returns the defaults by ecosystem, under the names package lsp
// uses ("go", "rust", "typescript", "python"). Each call returns copies
// the caller may change.
//
// Only the test entries of Go and Rust are run for real by this
// repository's tests. Node's and Python's are the usual commands of those
// ecosystems, unrun here.
func Shipped() map[string][]Default {
	goTests := []string{"**/*_test.go", "**/testdata/**"}
	goBuild := func() *agentworkspace.Baseline {
		return &agentworkspace.Baseline{Build: []agentworkspace.PlanCommand{
			// Compiles the tests at the pin, which fills the build cache the
			// run starts from.
			goCmd("go", "test", "-count=1", "-run", "^$", "./..."),
		}}
	}
	return map[string][]Default{
		"go": {
			{
				Kind:        "test",
				Description: "go test over every package of the module, judged by the tests as they were at the start",
				Plan: agentworkspace.Plan{
					Baseline:       goBuild(),
					Run:            []agentworkspace.PlanCommand{goCmd("go", "test", "-json", "-count=1", "./...")},
					Restore:        append([]string(nil), goTests...),
					TimeoutSeconds: 600,
				},
				Reader:    "go-test-json",
				Tests:     goTests,
				Manifests: []string{"go.mod", "go.sum"},
				Tested:    true,
			},
			{
				Kind:        "vet",
				Description: "go vet over every package of the module",
				Plan: agentworkspace.Plan{
					Baseline:       goBuild(),
					Run:            []agentworkspace.PlanCommand{goCmd("go", "vet", "./...")},
					TimeoutSeconds: 600,
				},
				Reader:    "exit",
				Manifests: []string{"go.mod", "go.sum"},
			},
		},
		"rust": {{
			Kind:        "test",
			Description: "cargo test over the workspace, without stopping at the first failing test binary",
			Plan: agentworkspace.Plan{
				// Unit tests inside src files cannot be restored apart from
				// the source they sit in, so only the tests directories are.
				Run:            []agentworkspace.PlanCommand{cargoTestCmd()},
				Restore:        []string{"tests/**", "**/tests/**"},
				TimeoutSeconds: 1200,
			},
			// The exit status alone does not say what ran: a test that calls
			// std::process::exit(0) ends its binary and cargo still succeeds.
			Reader:    "cargo-test",
			Tests:     []string{"tests/**", "**/tests/**"},
			Manifests: []string{"Cargo.toml", "Cargo.lock"},
			Tested:    true,
		}},
		"typescript": {{
			Kind:        "test",
			Description: "npm test, with the test files laid back from the start",
			Plan: agentworkspace.Plan{
				Run: []agentworkspace.PlanCommand{cmd("", "npm", "test")},
				Restore: []string{
					"**/*.test.ts", "**/*.test.js", "**/*.spec.ts", "**/*.spec.js", "**/__tests__/**",
				},
				TimeoutSeconds: 600,
			},
			// What npm test prints depends on the runner the project picked,
			// so the exit status judges.
			Reader: "exit",
			Tests: []string{
				"**/*.test.ts", "**/*.test.js", "**/*.spec.ts", "**/*.spec.js", "**/__tests__/**",
			},
		}},
		"python": {{
			Kind:        "test",
			Description: "pytest, with the test files and conftest.py laid back from the start",
			Plan: agentworkspace.Plan{
				// A junit report would need a file the run writes, and the
				// run step has {out} read-only, so the exit status judges.
				Run:            []agentworkspace.PlanCommand{cmd("", "python", "-m", "pytest", "-q", "-rf")},
				Restore:        []string{"tests/**", "**/test_*.py", "**/*_test.py", "**/conftest.py"},
				TimeoutSeconds: 600,
			},
			Reader: "exit",
			Tests:  []string{"tests/**", "**/test_*.py", "**/*_test.py", "**/conftest.py"},
		}},
	}
}
