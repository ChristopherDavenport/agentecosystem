package checks

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// The check of a Node project: docs/node-checks.md. The runner is read from
// the person's test script, called by its own file and judged by its report,
// since the script is the session's to change and an exit status says little
// of what ran.

const (
	jsTestReader       = "js-test"
	nodeTimeoutSeconds = 600
	// A build is part of the plan's time, and one that watches ends by it.
	nodeBuildTimeoutSeconds = 1200
)

// A nodeRun is one call of a runner in a package.
type nodeRun struct {
	dir, rel string // the package, in the tree and in the project
	script   nodeScript
	// at is the way from the package to where the runner is installed, and
	// version the lockfile's, "" when it gives none.
	at, version string
	// ignoresErrors is set where vitest's config may let a process that died pass.
	ignoresErrors bool
}

// run reads a package's test script. It is nil, with no error, for a package
// with none.
func (p *nodeProject) run(dir, rel string, pkg nodePackage) (*nodeRun, error) {
	if pkg.test == "" {
		return nil, nil
	}
	s, err := readScript(pkg.test)
	if err != nil {
		return nil, err
	}
	r := &nodeRun{dir: dir, rel: rel, script: s, at: "."}
	if s.runner == runnerNode {
		return r, nil
	}
	installed, version, ok := p.lock.at(p.pnpm(), rel, s.runner)
	switch {
	case ok:
	case p.unlocked:
		return nil, fmt.Errorf("it does not depend on %s", s.runner)
	default:
		return nil, fmt.Errorf("its lockfile installs no %s for it", s.runner)
	}
	if err := supported(s.runner, version); err != nil {
		return nil, err
	}
	r.version = version
	if up := depth(rel) - depth(installed); up > 0 {
		r.at = strings.TrimSuffix(strings.Repeat("../", up), "/")
	}
	return r, nil
}

// oldestRunner is the first major version of each runner that is read. A
// newer one than is known is taken to be as the newest.
var oldestRunner = map[string]int{runnerVitest: 2, runnerJest: 29}

// supported refuses a version the lockfile says is older than what is read.
// One that cannot be told is taken as it is.
func supported(runner, version string) error {
	version, _, _ = strings.Cut(version, "(") // pnpm adds what it was installed with
	major, _, _ := strings.Cut(version, ".")
	if n, err := strconv.Atoi(major); err == nil && n < oldestRunner[runner] {
		return fmt.Errorf("it runs %s %s, which is older than %d", runner, word(version), oldestRunner[runner])
	}
	return nil
}

func depth(rel string) int {
	if rel == "" {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

// command is the run as a command, printed as package reader reads it.
func (r *nodeRun) command() agentworkspace.PlanCommand {
	s := r.script
	var argv []string
	switch s.runner {
	case runnerVitest:
		// vitest 5 writes its report to a file unless one is named.
		argv = append([]string{"node", r.at + "/node_modules/vitest/vitest.mjs", "run", "--reporter=json", "--outputFile=/dev/stdout"}, s.args...)
	case runnerJest:
		// The report on stdout shares the pipe with what jest writes to
		// stderr, which lands inside a long one; a named file is written whole.
		argv = append([]string{"node", r.at + "/node_modules/jest/bin/jest.js", "--json", "--outputFile=/dev/stdout"}, s.args...)
	case runnerNode:
		argv = slices.Concat([]string{"node"}, s.args[:s.testAt+1], []string{"--test-reporter=" + reader.JSTestNodeReporter}, s.args[s.testAt+1:])
	}
	c := cmd(r.dir, argv...)
	c.Env = maps.Clone(s.env)
	return c
}

// nodeRuns are what a project's check runs, or why it runs none.
type nodeRuns struct {
	runs     []*nodeRun
	fallback bool   // the package manager's test script, judged by its exit
	skip     string // why there is no check
}

// runs says what a project runs: its own script where that is understood,
// else each member's that is, else its own through the package manager.
func (p *nodeProject) runs() nodeRuns {
	root, rootErr := p.run(p.dir, "", p.root)
	scripted := p.root.test != ""
	for _, m := range p.members {
		scripted = scripted || m.pkg.test != ""
	}
	switch {
	case !scripted && len(p.unproven.list) > 0:
		// The members are not known, so it cannot be said that none has one.
		return nodeRuns{skip: "it has no test script of its own, and " + p.unproven.lines()[0]}
	case !scripted:
		return nodeRuns{skip: "no package in it has a test script"}
	// Node's own runner with nothing to install needs no lockfile.
	case p.lockfile == "" && !p.unlocked && !(root != nil && root.script.runner == runnerNode && !p.root.deps && !p.root.workspaces):
		return nodeRuns{skip: "it has no lockfile this knows (" + strings.Join(nodeLockfiles, ", ") + "), so a place cannot install it"}
	}
	var out nodeRuns
	if root != nil {
		out.runs = []*nodeRun{root}
	}
	for _, m := range p.members {
		r, err := p.run(m.dir, m.rel, m.pkg)
		switch {
		case err != nil:
			p.unproven.say(m.dir, "the test script of "+place+" is not understood, so its tests may not be run: "+err.Error(),
				"the test scripts of "+place+" are not understood, so their tests may not be run: "+err.Error())
		case r == nil:
		case root == nil:
			out.runs = append(out.runs, r)
		case r.script.runner != root.script.runner:
			own := " and the project's own script, which is the one command, " + root.script.runner
			p.unproven.say(m.dir, "the tests of "+place+" are not run: it uses "+r.script.runner+own, "the tests of "+place+" are not run: they use "+r.script.runner+own)
		}
	}
	switch {
	case root != nil:
	case len(out.runs) > 0:
		switch {
		case p.root.test == "":
		case callsMembers(p.root.test):
			p.note("the test script of %s is not run itself: it calls the members'", dirName(p.dir))
		default:
			p.doubt("the test script of %s is not run, only the members', and it does more than call theirs: %v", dirName(p.dir), rootErr)
		}
	case p.root.test == "":
		return nodeRuns{skip: "it has no test script of its own and its members' are not understood"}
	default:
		out.fallback = true
		p.doubt("the test script of %s is not understood (%v), so only the exit status of the package manager's test says how it went", dirName(p.dir), rootErr)
	}
	return out
}

// manager is the package manager that installs the project.
func (p *nodeProject) manager() string {
	if p.pnpm() {
		return "pnpm"
	}
	return "npm"
}

// setup installs what the lockfile holds, or package.json where there is none,
// from the place's caches alone, and runs no script of the packages'.
func (p *nodeProject) setup() []agentworkspace.PlanCommand {
	switch {
	case p.unlocked && (p.root.deps || p.root.workspaces):
		return []agentworkspace.PlanCommand{cmd(p.dir, "npm", "install", "--offline", "--no-package-lock", "--ignore-scripts", "--no-audit", "--no-fund")}
	case p.lockfile == "":
		return nil
	case p.pnpm():
		c := pnpm(p.dir, "install", "--offline", "--frozen-lockfile", "--ignore-scripts", "--ignore-pnpmfile")
		// Else pnpm installs the workspace above, and nothing here.
		if p.outsideWorkspace {
			c.Argv = append(c.Argv, "--ignore-workspace")
		}
		return []agentworkspace.PlanCommand{c}
	}
	return []agentworkspace.PlanCommand{cmd(p.dir, "npm", "ci", "--offline", "--ignore-scripts", "--no-audit", "--no-fund")}
}

// pnpm is a pnpm command that does what it says with the pnpm that is there.
// One that package.json pins to another version would else fetch that one
// first, which a place cannot: pnpm 10 is stopped by the first flag, 11 by
// the second. 11 also installs before a script where it finds the install not
// to its liking, scripts and all, which the third stops. Each passes over
// what it does not know. The flags do not reach a pnpm that a script calls, and
// the variables do. The first is in capitals because pnpm 10 gives a script the
// other spelling empty, which is no answer; it stops the third by itself.
func pnpm(dir string, args ...string) agentworkspace.PlanCommand {
	c := cmd(dir, "pnpm")
	c.Env = map[string]string{
		"NPM_CONFIG_MANAGE_PACKAGE_MANAGER_VERSIONS": "false",
		"pnpm_config_pm_on_fail":                     "ignore",
		"pnpm_config_verify_deps_before_run":         "false",
	}
	c.Argv = append(c.Argv, "--config.manage-package-manager-versions=false", "--config.pm-on-fail=ignore", "--config.verify-deps-before-run=false")
	c.Argv = append(c.Argv, args...)
	return c
}

// nodeFallback is the check that knows nothing of the runner: the package
// manager's test, judged by its exit status. CI is set because react-scripts and
// others watch for changes without it, terminal or none, and so never end. It is
// set for the test alone: some builds take warnings for errors under it.
func nodeFallback(manager string) Default {
	test := cmd("", manager, "test")
	if manager == "pnpm" {
		test = pnpm("", "test")
	}
	if test.Env == nil {
		test.Env = map[string]string{}
	}
	test.Env["CI"] = "true"
	tests := nodeTestPatterns()
	return Default{
		Kind:        "test",
		Description: manager + " test, judged by its exit status, with the test files laid back from the start",
		Plan: agentworkspace.Plan{
			Run:            []agentworkspace.PlanCommand{test},
			Restore:        tests,
			TimeoutSeconds: nodeTimeoutSeconds,
		},
		Reader: "exit",
		Tests:  slices.Clone(tests),
	}
}

func describeRuns(runs []*nodeRun) string {
	var used []string
	for _, r := range runs {
		name := r.script.runner
		if name == runnerNode {
			name = "node --test"
		}
		if !slices.Contains(used, name) {
			used = append(used, name)
		}
	}
	of := ""
	if len(runs) > 1 {
		of = fmt.Sprintf(" in each of %d packages", len(runs))
	}
	return strings.Join(used, " and ") + of + ", judged by the report, with the test files laid back from the start"
}

// check makes a project's check from what it runs.
func (p *nodeProject) check(ctx context.Context, t *nodeTree, found *nodeFound, r nodeRuns) Default {
	var d Default
	if r.fallback {
		d = nodeFallback(p.manager())
		d.Plan.Run[0].Dir = p.dir
	} else {
		d = Default{Kind: "test", Description: describeRuns(r.runs), Reader: jsTestReader, Tested: true,
			Plan: agentworkspace.Plan{TimeoutSeconds: nodeTimeoutSeconds}}
		for _, run := range r.runs {
			d.Plan.Run = append(d.Plan.Run, run.command())
		}
	}
	d.Setup = p.setup()
	d.Plan.Build = p.builds(t, r)
	if len(d.Plan.Build) > 0 {
		d.Plan.TimeoutSeconds = nodeBuildTimeoutSeconds
	}
	p.notRun()
	f := p.files(t, found, r)
	d.Plan.Restore, d.Plan.Remove, d.Manifests = f.restore, f.remove, f.manifests
	d.Tests = slices.Clone(f.restore)
	if !r.fallback {
		d.Expect, d.ExpectNotes = p.expect(ctx, t, found, r.runs)
	}
	d.Unproven = p.unproven.lines()
	return d
}

// notRun notes the project's own scripts that neither the setup, the build
// nor the run calls.
func (p *nodeProject) notRun() {
	note := func(dir string, pkg nodePackage) {
		for _, name := range pkg.unrun {
			p.notes.say(dir, "the "+name+" script of "+place+" is not run, and no install script is, so what it would make is not there",
				"the "+name+" scripts of "+place+" are not run, and no install script is, so what they would make is not there")
		}
	}
	note(p.dir, p.root)
	for _, m := range p.members {
		note(m.dir, m.pkg)
	}
}

// A nodeCheck is the check of one project.
type nodeCheck struct {
	dir   string
	def   Default
	notes []string
}

// nodeChecks finds the Node projects of a tree and makes their checks,
// saying in rep which get none and why.
func nodeChecks(ctx context.Context, fsys *nodeTree, marked []string, opts walk.Options, rep *Report) ([]nodeCheck, error) {
	found, wrep, err := findNode(ctx, fsys, marked, opts)
	rep.DirsCut = rep.DirsCut || wrep.DirsCut
	rep.EntriesCut = rep.EntriesCut || wrep.EntriesCut
	if err != nil {
		return nil, err
	}
	skipped := found.skipped
	runs := map[*nodeProject]nodeRuns{}
	var checked []string // projects that have a check
	for _, p := range found.projects {
		r := p.runs()
		runs[p] = r
		if r.skip != "" {
			skipped = append(skipped, [2]string{p.dir, r.skip})
		} else if !r.fallback {
			checked = append(checked, p.dir)
		}
	}
	var out []nodeCheck
	// Deepest first: a script like "cd server && npm test" is the check of
	// the project below, and that one has to be settled first.
	for _, p := range slices.Backward(found.projects) {
		r := runs[p]
		if r.skip != "" {
			continue
		}
		if r.fallback {
			if slices.ContainsFunc(checked, func(d string) bool {
				return d != p.dir && within(d, p.dir) && namesPath(p.root.test, strings.TrimPrefix(strings.TrimPrefix(d, p.dir), "/"))
			}) {
				skipped = append(skipped, [2]string{p.dir, "its test script is not understood, and names a project below it that has a check of its own"})
				continue
			}
			checked = append(checked, p.dir)
		}
		// What was not searched may hold a package or a project of its own.
		// A member is known from the lockfile, however far down it is.
		known := slices.Clone(found.packages)
		for _, m := range p.members {
			known = append(known, m.dir)
		}
		if wrep.EntriesCut || fsys.unfound(p.dir, wrep.Cut, known) {
			p.doubt("the search for packages did not go through all that is below %s, so one further down is neither found nor checked", dirName(p.dir))
		}
		def := p.check(ctx, fsys, &found, r)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out = append(out, nodeCheck{dir: p.dir, def: def, notes: p.notes.lines()})
	}
	slices.Reverse(out)
	rep.skip(skipped)
	return out, nil
}

// namesPath says whether a script has the directory rel, or a path below it, as a word.
func namesPath(script, rel string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(script, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-@+", r)
	}), func(word string) bool { return within(path.Clean(word), rel) })
}

// skip lists the projects that get no check, a bounded number of them.
func (rep *Report) skip(skipped [][2]string) {
	slices.SortFunc(skipped, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	for i, s := range skipped {
		if i == maxSkipped {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("and %d more", len(skipped)-i))
			return
		}
		rep.Skipped = append(rep.Skipped, dirName(s[0])+": "+s[1])
	}
}
