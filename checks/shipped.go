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
	// Tested says whether this repository's tests run the check for
	// real. The others are the ecosystems' usual commands, unrun here.
	Tested bool `json:"tested"`
}

func cmd(dir string, argv ...string) agentworkspace.PlanCommand {
	return agentworkspace.PlanCommand{Argv: argv, Dir: dir}
}

// Shipped returns the defaults by ecosystem, under the names package lsp
// uses ("go", "rust", "typescript", "python"). Each call returns copies
// the caller may change.
//
// Only the Go entries are run for real by this repository's tests.
// Rust's, Node's and Python's are the usual commands of those
// ecosystems, unrun here.
func Shipped() map[string][]Default {
	goTests := []string{"**/*_test.go", "**/testdata/**"}
	goBuild := &agentworkspace.Baseline{Build: []agentworkspace.PlanCommand{
		// Compiles the tests at the pin, which fills the build cache the
		// run starts from.
		cmd("", "go", "test", "-count=1", "-run", "^$", "./..."),
	}}
	return map[string][]Default{
		"go": {
			{
				Kind:        "test",
				Description: "go test over every package of the module, judged by the tests as they were at the start",
				Plan: agentworkspace.Plan{
					Baseline:       goBuild,
					Run:            []agentworkspace.PlanCommand{cmd("", "go", "test", "-json", "-count=1", "./...")},
					Restore:        append([]string(nil), goTests...),
					TimeoutSeconds: 600,
				},
				Reader: "go-test-json",
				Tests:  goTests,
				Tested: true,
			},
			{
				Kind:        "vet",
				Description: "go vet over every package of the module",
				Plan: agentworkspace.Plan{
					Baseline:       goBuild,
					Run:            []agentworkspace.PlanCommand{cmd("", "go", "vet", "./...")},
					TimeoutSeconds: 600,
				},
				Reader: "exit",
			},
		},
		"rust": {{
			Kind:        "test",
			Description: "cargo test over the workspace, without stopping at the first failing test binary",
			Plan: agentworkspace.Plan{
				// The offline settings are the ecosystem's (CARGO_NET_OFFLINE
				// in agentworkspace's ecosystems.json), not repeated here.
				// Unit tests inside src files cannot be restored apart from
				// the source they sit in, so only the tests directories are.
				Run:            []agentworkspace.PlanCommand{cmd("", "cargo", "test", "--no-fail-fast")},
				Restore:        []string{"tests/**", "**/tests/**"},
				TimeoutSeconds: 1200,
			},
			// libtest's text output has no reader here: the exit status judges.
			Reader: "exit",
			Tests:  []string{"tests/**", "**/tests/**"},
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
