package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// pkg is a package.json with a test script, and other keys given as JSON.
func pkg(script string, more ...string) string {
	out := []string{`"name":"x"`}
	if script != "" {
		out = append(out, `"scripts":{"test":`+strconv.Quote(script)+`}`)
	}
	return "{" + strings.Join(append(out, more...), ",") + "}"
}

// npmLock is a package-lock.json with these keys of "packages".
func npmLock(keys ...string) string {
	var out []string
	for _, k := range append([]string{""}, keys...) {
		out = append(out, strconv.Quote(k)+":{}")
	}
	return `{"lockfileVersion":3,"packages":{` + strings.Join(out, ",") + "}}"
}

// pnpmLock is a pnpm-lock.yaml of importers, each with its dependencies.
func pnpmLock(importers map[string]string) string {
	var b strings.Builder
	b.WriteString("lockfileVersion: '9.0'\n\nimporters:\n")
	for _, dir := range slices.Sorted(maps.Keys(importers)) {
		deps := strings.Fields(importers[dir])
		if len(deps) == 0 {
			fmt.Fprintf(&b, "\n  %s: {}\n", dir)
			continue
		}
		fmt.Fprintf(&b, "\n  %s:\n    devDependencies:\n", dir)
		for _, d := range deps {
			fmt.Fprintf(&b, "      %s:\n        specifier: 1\n        version: 99.0.0\n", d)
		}
	}
	return b.String()
}

// shown is a run command as "dir: argv", node's reporter cut short.
func shown(cmds []agentworkspace.PlanCommand) []string {
	var out []string
	for _, c := range cmds {
		argv := strings.ReplaceAll(strings.Join(c.Argv, " "), reader.JSTestNodeReporter, "R")
		for _, k := range slices.Sorted(maps.Keys(c.Env)) {
			// Every pnpm command has the same others: TestPnpmReachesTheScripts.
			if c.Argv[0] == "pnpm" && k != "CI" {
				continue
			}
			argv = k + "=" + c.Env[k] + " " + argv
		}
		out = append(out, c.Dir+": "+argv)
	}
	return out
}

const (
	vitestAt  = "/node_modules/vitest/vitest.mjs run --reporter=json --outputFile=/dev/stdout"
	jestAt    = "/node_modules/jest/bin/jest.js --json --outputFile=/dev/stdout"
	nodeR     = "--test-reporter=R"
	npmCI     = "npm ci --offline --ignore-scripts --no-audit --no-fund"
	npmNoLock = "npm install --offline --no-package-lock --ignore-scripts --no-audit --no-fund"
	pnpmAs    = "pnpm --config.manage-package-manager-versions=false --config.pm-on-fail=ignore --config.verify-deps-before-run=false"
	pnpmCI    = pnpmAs + " install --offline --frozen-lockfile --ignore-scripts --ignore-pnpmfile"
)

type wantCheck struct {
	name     string
	run      []string
	setup    string // "dir: argv"
	reader   string
	unproven []string // a part of each, in order
	notes    []string // parts that some note holds
}

func TestDiscoverNode(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		checks  []wantCheck
		skipped []string
	}{
		{
			name: "a workspace with a script of its own",
			files: map[string]string{
				"package.json":            pkg("vitest run", `"workspaces":["packages/*"]`),
				"package-lock.json":       npmLock("packages/a", "node_modules/vitest"),
				"packages/a/package.json": pkg("vitest run"),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{": node ." + vitestAt}, setup: ": " + npmCI, reader: "js-test"}},
		},
		{
			name: "members' scripts, where the root's does more than call them",
			files: map[string]string{
				"package.json": pkg("npm run test:scripts && npm run test --workspaces --if-present", `"workspaces":["packages/*"]`, `"packageManager":"npm@11"`),
				"package-lock.json": npmLock("packages/a", "packages/b", "packages/c", "packages/d", "packages/e/f",
					"node_modules/vitest", "packages/b/node_modules/vitest"),
				"packages/a/package.json":   pkg("vitest --run"),
				"packages/b/package.json":   pkg("vitest run"),
				"packages/c/package.json":   pkg("node --test --test-reporter=dot test/*.test.ts"),
				"packages/d/package.json":   pkg("playwright test"),
				"packages/e/f/package.json": pkg("CI=1 vitest run"),
			},
			checks: []wantCheck{{
				name: "typescript-test",
				run: []string{
					"packages/a: node ../.." + vitestAt,
					"packages/b: node ." + vitestAt,
					"packages/c: node --test " + nodeR + " test/*.test.ts",
					"packages/e/f: CI=1 node ../../.." + vitestAt,
				},
				setup: ": " + npmCI, reader: "js-test",
				unproven: []string{`test script of "packages/d" is not understood`, "does more than call theirs"},
			}},
		},
		{
			name: "a root script that only calls the members'",
			files: map[string]string{
				"package.json":      pkg("npm run test --workspaces --if-present", `"workspaces":["a"]`),
				"package-lock.json": npmLock("a", "node_modules/vitest"),
				"a/package.json":    pkg("vitest run"),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{"a: node .." + vitestAt}, setup: ": " + npmCI, reader: "js-test",
				notes: []string{"it calls the members'"}}},
		},
		{
			name: "runners older than are read",
			files: map[string]string{
				"package.json":      pkg("npm test --workspaces", `"workspaces":["a","b"]`),
				"package-lock.json": `{"packages":{"":{},"a":{},"b":{},"node_modules/vitest":{"version":"1.6.1"},"node_modules/jest":{"version":"29.7.0"}}}`,
				"a/package.json":    pkg("vitest run"),
				"b/package.json":    pkg("jest"),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{"b: node .." + jestAt}, setup: ": " + npmCI, reader: "js-test",
				unproven: []string{`it runs vitest "1.6.1", which is older than 2`}}},
		},
		{
			name: "pnpm under another workspace",
			files: map[string]string{
				"pnpm-workspace.yaml":   "packages:\n  - apps/*\n",
				"tool/x/package.json":   pkg("node --test"),
				"tool/x/pnpm-lock.yaml": pnpmLock(map[string]string{".": ""}),
			},
			checks: []wantCheck{{name: "typescript-test-tool-x", run: []string{"tool/x: node --test " + nodeR}, setup: "tool/x: " + pnpmCI + " --ignore-workspace", reader: "js-test"}},
		},
		{
			name: "pnpm: the member's runner, else the root's",
			files: map[string]string{
				"package.json":   pkg("pnpm -r test"),
				"pnpm-lock.yaml": pnpmLock(map[string]string{".": "vitest", "a": "", "b": "vitest", "c": "jest", "d": ""}),
				"a/package.json": pkg("vitest run --passWithNoTests"),
				"b/package.json": pkg("vitest run"),
				"c/package.json": pkg("jest"),
				"d/package.json": pkg("jest"),
			},
			checks: []wantCheck{{
				name: "typescript-test",
				run: []string{
					"a: node .." + vitestAt + " --passWithNoTests",
					"b: node ." + vitestAt,
					"c: node ." + jestAt,
				},
				setup: ": " + pnpmCI, reader: "js-test",
				unproven: []string{`test script of "d" is not understood, so its tests may not be run: its lockfile installs no jest`},
				notes:    []string{"it calls the members'"},
			}},
		},
		{
			name: "a member of another runner than the root's",
			files: map[string]string{
				"package.json":      pkg("node --test", `"workspaces":["a"]`),
				"package-lock.json": npmLock("a", "node_modules/vitest"),
				"a/package.json":    pkg("vitest run"),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{": node --test " + nodeR}, setup: ": " + npmCI, reader: "js-test",
				unproven: []string{`the tests of "a" are not run`}}},
		},
		{
			name: "a script that is the project below's",
			files: map[string]string{
				"package.json":             pkg("cd server && npm test"),
				"package-lock.json":        npmLock(),
				"server/package.json":      pkg("vitest run"),
				"server/package-lock.json": npmLock("node_modules/vitest"),
			},
			checks: []wantCheck{{name: "typescript-test-server", run: []string{"server: node ." + vitestAt}, setup: "server: " + npmCI, reader: "js-test",
				notes: []string{"restore patterns match at any depth"}}},
			skipped: []string{"the root: its test script is not understood, and names a project below"},
		},
		{
			name: "a script that has the name of a project below in another word",
			files: map[string]string{
				"package.json":             pkg("serverless test && node api.js"),
				"package-lock.json":        npmLock(),
				"api/package.json":         pkg("vitest run"),
				"api/package-lock.json":    npmLock("node_modules/vitest"),
				"server/package.json":      pkg("vitest run"),
				"server/package-lock.json": npmLock("node_modules/vitest"),
			},
			checks: []wantCheck{
				{name: "typescript-test", run: []string{": CI=true npm test"}, setup: ": " + npmCI, reader: "exit", unproven: []string{"is not understood"}},
				{name: "typescript-test-api", run: []string{"api: node ." + vitestAt}, setup: "api: " + npmCI, reader: "js-test"},
				{name: "typescript-test-server", run: []string{"server: node ." + vitestAt}, setup: "server: " + npmCI, reader: "js-test"},
			},
		},
		{
			name: "a script not understood, over projects it does not call",
			files: map[string]string{
				"package.json":                   pkg("lint && ava"),
				"package-lock.json":              npmLock(),
				"examples/one/package.json":      pkg("vitest run"),
				"examples/one/package-lock.json": npmLock("node_modules/vitest"),
			},
			checks: []wantCheck{
				{name: "typescript-test", run: []string{": CI=true npm test"}, setup: ": " + npmCI, reader: "exit", unproven: []string{"is not understood"}},
				{name: "typescript-test-examples-one", run: []string{"examples/one: node ." + vitestAt}, setup: "examples/one: " + npmCI, reader: "js-test"},
			},
		},
		{
			name: "nothing understood",
			files: map[string]string{
				"package.json":   pkg("playwright test", `"devDependencies":{"@playwright/test":"1"}`),
				"pnpm-lock.yaml": pnpmLock(map[string]string{".": "@playwright/test"}),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{": CI=true " + pnpmAs + " test"}, setup: ": " + pnpmCI, reader: "exit",
				unproven: []string{"is not understood"}}},
		},
		{
			name: "a lockfile that cannot be read",
			files: map[string]string{
				"package.json":   pkg("vitest run"),
				"pnpm-lock.yaml": "nonsense\n",
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{": CI=true " + pnpmAs + " test"}, setup: ": " + pnpmCI, reader: "exit",
				unproven: []string{"pnpm-lock.yaml cannot be read", "installs no vitest"}}},
		},
		{
			name: "members a lockfile names that are not taken",
			files: map[string]string{
				"p/package.json":         pkg("node --test"),
				"p/package-lock.json":    npmLock("../out", "a*", "gone", "/abs"),
				"p/a*/package.json":      pkg("playwright test"),
				"out/package.json":       pkg(""),
				"p/nested/package.json":  pkg("playwright test"),
				"p/nested/tsconfig.json": "{}",
			},
			checks: []wantCheck{{name: "typescript-test-p", run: []string{"p: node --test " + nodeR}, setup: "p: " + npmCI, reader: "js-test",
				notes: []string{`3 packages ("../out", "/abs", "a*") the lockfile names are left out`, `member "gone" has no package.json`}}},
			skipped: []string{`"out": no package in it has a test script`},
		},
		{
			name: "a member with a lockfile of its own is a member",
			files: map[string]string{
				"package.json":                   pkg("", `"workspaces":["packages/*"]`),
				"package-lock.json":              npmLock("packages/a", "node_modules/vitest"),
				"packages/a/package.json":        pkg("vitest run"),
				"packages/a/npm-shrinkwrap.json": npmLock(),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{"packages/a: node ../.." + vitestAt}, setup: ": " + npmCI, reader: "js-test"}},
		},
		{
			name: "node's own runner needs no lockfile",
			files: map[string]string{
				"package.json": pkg("node --test"),
			},
			checks: []wantCheck{{name: "typescript-test", run: []string{": node --test " + nodeR}, reader: "js-test"}},
		},
		{
			name: "no lockfile: npm installs what package.json asks for",
			files: map[string]string{
				"deps/package.json":      pkg("node --test", `"peerDependencies":{"a":"*"}`),
				"other/package.json":     pkg("lint && ava", `"devDependencies":{"ava":"5"}`),
				"runner/package.json":    pkg("vitest run", `"devDependencies":{"vitest":"4"}`),
				"without/package.json":   pkg("jest", `"devDependencies":{"vitest":"4"}`),
				"workspace/package.json": pkg("node --test", `"workspaces":["a"]`),
			},
			checks: []wantCheck{
				{name: "typescript-test-deps", run: []string{"deps: node --test " + nodeR}, setup: "deps: " + npmNoLock, reader: "js-test", unproven: []string{"no lockfile, so its tests run with whichever versions"}},
				{name: "typescript-test-other", run: []string{"other: CI=true npm test"}, setup: "other: " + npmNoLock, reader: "exit", unproven: []string{"no lockfile", "is not understood"}},
				{name: "typescript-test-runner", run: []string{"runner: node ." + vitestAt}, setup: "runner: " + npmNoLock, reader: "js-test", unproven: []string{"no lockfile"}},
				{name: "typescript-test-without", run: []string{"without: CI=true npm test"}, setup: "without: " + npmNoLock, reader: "exit", unproven: []string{"no lockfile", "it does not depend on jest"}},
				{name: "typescript-test-workspace", run: []string{"workspace: node --test " + nodeR}, setup: "workspace: " + npmNoLock, reader: "js-test", unproven: []string{"members are not known"}},
			},
		},
		{
			name: "no check",
			files: map[string]string{
				"ts/tsconfig.json":         "{}",
				"none/package.json":        pkg(""),
				"init/package.json":        pkg(`echo "Error: no test specified" && exit 1`),
				"yarn/package.json":        pkg("jest"),
				"yarn/yarn.lock":           "",
				"berry/package.json":       pkg("jest", `"dependencies":{"a":"1"}`),
				"berry/.yarnrc.yml":        "",
				"ws/pnpm-workspace.yaml":   "",
				"ws/a/package.json":        pkg("jest", `"dependencies":{"a":"1"}`),
				"bun/package.json":         pkg("node --test", `"dependencies":{"a":"1"}`, `"packageManager":"bun@1"`),
				"pnpm/package.json":        pkg("vitest run"),
				"pnpm/pnpm-workspace.yaml": "",
				"bad/package.json":         "not json",
				"manager/package.json":     pkg("jest", `"packageManager":"yarn@4"`),
				"manager/pnpm-lock.yaml":   "",
				// The lockfile is of no use where no script is.
				"locked/package.json":      pkg(""),
				"locked/package-lock.json": npmLock(),
			},
			skipped: []string{
				`"bad": its package.json cannot be read`,
				`"berry": it has no lockfile`,
				`"bun": it has no lockfile`,
				`"init": no package in it has a test script`,
				`"locked": no package in it has a test script`,
				`"manager": it has no lockfile`,
				`"none": no package in it has a test script`,
				`"pnpm": it has no lockfile`,
				`"ts": it has no package.json`,
				`"ws/a": it has no lockfile`,
				`"yarn": it has no lockfile`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, rep, err := Discover(context.Background(), mapTree(tt.files), Options{Enabled: []string{"typescript"}})
			if err != nil {
				t.Fatal(err)
			}
			if len(ds) != len(tt.checks) {
				t.Fatalf("checks = %s, skipped = %q", names(ds), rep.Skipped)
			}
			for i, want := range tt.checks {
				d := ds[i].Default
				if ds[i].Name != want.name || !slices.Equal(shown(d.Plan.Run), want.run) {
					t.Errorf("%s runs %q, want %s %q", ds[i].Name, shown(d.Plan.Run), want.name, want.run)
				}
				if got := strings.Join(shown(d.Setup), "; "); got != want.setup {
					t.Errorf("setup = %q, want %q", got, want.setup)
				}
				if d.Reader != want.reader || d.Tested != (want.reader == "js-test") {
					t.Errorf("reader = %s, tested = %v", d.Reader, d.Tested)
				}
				if !slices.EqualFunc(d.Unproven, want.unproven, strings.Contains) {
					t.Errorf("unproven = %q, want %q", d.Unproven, want.unproven)
				}
				for _, n := range want.notes {
					if !strings.Contains(strings.Join(ds[i].Notes, "\n"), n) {
						t.Errorf("notes = %q, lack %q", ds[i].Notes, n)
					}
				}
				if err := d.Plan.Check(); err != nil {
					t.Error(err)
				}
				if d.Plan.Build != nil || !slices.Equal(d.Tests, d.Plan.Restore) || len(d.Description) > 200 {
					t.Errorf("default = %+v", d)
				}
			}
			if !slices.EqualFunc(rep.Skipped, tt.skipped, strings.Contains) {
				t.Errorf("skipped = %q, want %q", rep.Skipped, tt.skipped)
			}
		})
	}
}

// A plan names nothing outside the repository its project is in: a place with
// several would refuse it whole.
func TestNodePlansStayInTheirRepository(t *testing.T) {
	ds, _, err := Discover(context.Background(), mapTree(map[string]string{
		"a/.git/HEAD": "", "b/.git/HEAD": "",
		"a/web/package.json": pkg("vitest run"), "a/web/package-lock.json": npmLock("node_modules/vitest"),
	}), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
	p := ds[0].Default.Plan
	for _, pattern := range slices.Concat(p.Restore, p.Remove) {
		if !strings.HasPrefix(pattern, "**/") && !strings.HasPrefix(pattern, "a/") {
			t.Errorf("pattern %q is outside the repository", pattern)
		}
	}
	if !slices.Contains(p.Remove, "a/vite.config.ts") || !slices.Contains(p.Remove, "a/.npmrc") {
		t.Errorf("remove = %v", p.Remove)
	}
}

// What is said of many packages is said once, with the first few named.
func TestNodeReasonsAreGrouped(t *testing.T) {
	files := map[string]string{}
	var members []string
	for i := range 57 {
		m := fmt.Sprintf("p%02d", i)
		members = append(members, m)
		files[m+"/package.json"] = `{"scripts":{"test":"wireit","prepare":"x"}}`
	}
	members = append(members, "ok", "gone")
	files["ok/package.json"] = pkg("vitest run")
	files["ok/vitest.config.ts"] = "export default mergeConfig(a, b)"
	files["package.json"] = pkg("", `"workspaces":["*"]`)
	files["package-lock.json"] = npmLock(append(members, "node_modules/vitest")...)
	ds, _, err := Discover(context.Background(), mapTree(files), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
	want := []string{
		`the test scripts of 57 packages ("p00", "p01", "p02" and 54 more) are not understood, so their tests may not be run: it calls "wireit"`,
		`which files vitest runs in "ok" cannot be told, so no test there is expected: "ok/vitest.config.ts": what it exports is not written out`,
	}
	if got := ds[0].Default.Unproven; !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("unproven = %q", got)
	}
	notes := strings.Join(ds[0].Notes, "\n")
	for _, note := range []string{`the lockfile's member "gone" has no package.json`, `the prepare scripts of 57 packages ("p00", "p01", "p02" and 54 more) are not run`} {
		if !strings.Contains(notes, note) {
			t.Errorf("notes = %q, lack %q", ds[0].Notes, note)
		}
	}
}

// A project below which the search stopped is not proven; one beside it is.
func TestNodeSearchCutShortIsSaid(t *testing.T) {
	// Below "a" there is a package further down than is searched; below "m"
	// only other files.
	deep := map[string]string{
		"a/package.json": pkg("node --test"), "a/b/c/d/e/package.json": pkg(""),
		"m/package.json": pkg("node --test"), "m/b/c/d/e/f.txt": "",
		"z/package.json": pkg("node --test"), "z/b.txt": "",
		// A member that far down is known all the same.
		"y/package.json": pkg("node --test", `"workspaces":["b/c/d/e"]`), "y/package-lock.json": npmLock("b/c/d/e"), "y/b/c/d/e/package.json": pkg(""),
	}
	for name, tt := range map[string]struct {
		opts Options
		cut  []bool
	}{
		"too deep":        {Options{MaxDepth: 4}, []bool{true, false, false, false}},
		"deep enough":     {Options{}, []bool{false, false, false, false}},
		"too many files":  {Options{MaxEntries: 9}, []bool{true}},
		"too many places": {Options{MaxDirs: 4}, []bool{true}},
	} {
		tt.opts.Enabled = []string{"typescript"}
		ds, rep, err := Discover(context.Background(), mapTree(deep), tt.opts)
		if err != nil || len(ds) < len(tt.cut) {
			t.Fatalf("%s: checks = %s, %+v, %v", name, names(ds), rep, err)
		}
		for i, want := range tt.cut {
			got := strings.Contains(strings.Join(ds[i].Default.Unproven, "\n"), "did not go through all")
			if got != want {
				t.Errorf("%s: %s unproven = %q", name, ds[i].Name, ds[i].Default.Unproven)
			}
		}
	}
}

// lacks gives the names that are not on a list.
func lacks(list []string, names ...string) []string {
	return slices.DeleteFunc(names, func(n string) bool { return slices.Contains(list, n) })
}

func TestNodeProtectedFiles(t *testing.T) {
	files := map[string]string{
		".git/HEAD":                   "",
		"web/package.json":            pkg("vitest run --config vitest.ci.ts", `"workspaces":["a"]`),
		"web/package-lock.json":       npmLock("a", "node_modules/vitest"),
		"web/vitest.ci.ts":            "",
		"web/vite.config.ts":          "",
		"web/tsconfig.json":           "{}",
		"web/a/package.json":          pkg("vitest run"),
		"web/a/vitest.config.mts":     "",
		"web/src/deeper/package.json": pkg(""),
		".npmrc":                      "",
		"vitest.config.ts":            "",
	}
	ds, _, err := Discover(context.Background(), mapTree(files), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
	d := ds[0].Default
	for _, l := range []struct {
		name      string
		list      []string
		has, none []string
	}{
		{
			name: "restore", list: d.Plan.Restore,
			has: []string{"**/*.test.ts", "**/*.spec.cjs", "**/__tests__/**", "**/__snapshots__/**", "**/__mocks__/**",
				"web/vitest.ci.ts", "web/a/vitest.config.mts"},
			// Above the project they are shown, not laid back.
			none: []string{"vitest.config.ts", "web/vite.config.ts", "**/test/**"},
		},
		{
			name: "remove", list: d.Plan.Remove,
			has: []string{"web/vitest.config.ts", "web/vitest.workspace.json", "web/a/vite.config.ts", "web/a/vitest.config.ts",
				"vite.config.js", "web/.npmrc", "web/a/.pnpmfile.cjs", "web/pnpm-workspace.yaml", "pnpm-workspace.yaml",
				"web/node_modules", "web/node_modules/**", "web/a/node_modules/**", "node_modules/**"},
			none: []string{"vitest.config.ts", "web/vite.config.ts", ".npmrc", "web/vitest.ci.ts", "web/jest.config.js"},
		},
		{
			name: "manifests", list: d.Manifests,
			has: []string{"web/package.json", "web/a/package.json", "web/src/deeper/package.json", "web/package-lock.json",
				"web/npm-shrinkwrap.json", "web/vite.config.ts", "web/tsconfig.json", "vitest.config.ts", ".npmrc"},
		},
	} {
		if missing := lacks(l.list, l.has...); len(missing) > 0 {
			t.Errorf("%s lacks %v", l.name, missing)
		}
		for _, n := range l.none {
			if slices.Contains(l.list, n) {
				t.Errorf("%s has %s", l.name, n)
			}
		}
	}
}

func TestNodeTestPathsAreRestored(t *testing.T) {
	files := map[string]string{
		"package.json":           pkg("node --test checks/*.js spec/**/*.ts verify.mjs tests src ../out.js 'a/{b,c'"),
		"checks/one.js":          "",
		"checks/two.test.js":     "",
		"checks/data.json":       "",
		"spec/x/y/deep.ts":       "",
		"spec/node_modules/n.ts": "",
		"verify.mjs":             "",
		"tests/helper.js":        "",
		"src/main.js":            "",
		"jest.config.js":         "",
	}
	ds, _, err := Discover(context.Background(), mapTree(files), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
	d := ds[0].Default
	var named []string
	for _, p := range d.Plan.Restore {
		if !strings.HasPrefix(p, "**/") {
			named = append(named, p)
		}
	}
	// A file a pattern by name has is not listed again, and a directory that
	// may hold source is not laid back whole.
	if want := []string{"checks/one.js", "spec/x/y/deep.ts", "verify.mjs", "tests/**"}; !slices.Equal(named, want) {
		t.Errorf("restored by name = %q, want %q", named, want)
	}
	if missing := lacks(d.Plan.Restore, "**/test/**", "**/*-test.js", "**/*_test.mjs", "**/test-*.ts", "**/test.cjs"); len(missing) > 0 {
		t.Errorf("restore lacks %v", missing)
	}
	// Node reads no runner's config.
	if slices.Contains(d.Plan.Remove, "jest.config.ts") || slices.Contains(d.Plan.Remove, "vitest.config.ts") {
		t.Errorf("remove = %v", d.Plan.Remove)
	}
	if !slices.EqualFunc(d.Unproven, []string{`"../out.js", which is outside`, `"a/{b,c" cannot be told`, "which files node runs"}, strings.Contains) {
		t.Errorf("unproven = %q", d.Unproven)
	}
}

func TestSkippedIsBounded(t *testing.T) {
	files := map[string]string{}
	for i := range maxSkipped + 5 {
		files[fmt.Sprintf("p%02d/package.json", i)] = pkg("")
	}
	_, rep, err := Discover(context.Background(), mapTree(files), Options{})
	if err != nil || len(rep.Skipped) != maxSkipped+1 || rep.Skipped[maxSkipped] != "and 5 more" {
		t.Fatalf("skipped = %q, %v", rep.Skipped, err)
	}
}

func TestNodeKinds(t *testing.T) {
	ds, rep, err := Discover(context.Background(), mapTree(map[string]string{"package.json": pkg("node --test")}), Options{Kinds: []string{"vet"}})
	if err != nil || len(ds) != 0 || len(rep.Skipped) != 0 {
		t.Fatalf("checks = %s, rep = %+v, %v", names(ds), rep, err)
	}
}

func TestMoveToMovesSetup(t *testing.T) {
	d := Default{Setup: []agentworkspace.PlanCommand{cmd("", "npm", "ci")}, Unproven: []string{"why"}}
	moved, _ := moveTo(d, "svc")
	if moved.Setup[0].Dir != "svc" || d.Setup[0].Dir != "" || !slices.Equal(moved.Unproven, d.Unproven) {
		t.Fatalf("moved = %+v from %+v", moved, d)
	}
}

func TestJudgeAny(t *testing.T) {
	result := func(test, outcome string) reader.Result {
		return reader.Result{Package: "a.test.js", Test: test, Outcome: outcome}
	}
	tests := []struct {
		name    string
		maySkip []string
		ran     []reader.Result
		missing bool
	}{
		{name: "nothing", missing: true},
		{name: "another file", ran: []reader.Result{{Package: "b.test.js", Test: "t", Outcome: reader.OutcomePass}}, missing: true},
		{name: "a pass", ran: []reader.Result{result("t", reader.OutcomePass)}},
		{name: "a failure", ran: []reader.Result{result("t", reader.OutcomeFail)}},
		{name: "a skip that is not allowed", ran: []reader.Result{result("t", reader.OutcomeSkip)}, missing: true},
		{name: "a skip that is", maySkip: []string{"t"}, ran: []reader.Result{result("t", reader.OutcomeSkip)}},
	}
	for _, tt := range tests {
		expect := []Expected{{Package: "a.test.js", Any: true, MaySkip: tt.maySkip}}
		missing, failed, skipped := Judge(expect, reader.Summary{Ran: tt.ran})
		var want []string
		if tt.missing {
			want = []string{"a.test.js"}
		}
		if !slices.Equal(missing, want) || failed != nil || skipped != nil {
			t.Errorf("%s: missing %q, failed %q, skipped %q", tt.name, missing, failed, skipped)
		}
	}
}

func TestMemberName(t *testing.T) {
	for name, want := range map[string]bool{
		"packages/a": true, "a": true, "packages/@s/a": true, "has space": true,
		"": false, ".": false, "..": false, "../a": false, "a/../../b": false, "/etc": false, "a//b": false, "a/": false,
		"a*": false, "a?": false, "[id]": false, "a{b}": false, `a\b`: false, ".git/a": false, "a\nb": false,
		"**": false, "node_modules/a": false, strings.Repeat("a/", maxMemberDepth) + "a": false,
	} {
		if got := memberName(name); got != want {
			t.Errorf("memberName(%q) = %v", name, got)
		}
	}
}

// The tests below run derived checks for real.

// nodeDir writes a tree and skips the test without a node of version 20 or
// later, or without one of the other tools named.
func nodeDir(t *testing.T, files map[string]string, tools ...string) string {
	t.Helper()
	version, err := exec.Command("node", "--version").Output()
	if err != nil {
		t.Skip("node does not run")
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(string(version)), "v"), ".")
	if n, err := strconv.Atoi(major); err != nil || n < 20 {
		t.Skipf("node %s is older than 20", version)
	}
	for _, tool := range tools {
		if err := exec.Command(tool, "--version").Run(); err != nil {
			t.Skipf("%s does not run", tool)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		writeFile(t, root, name, content)
	}
	return root
}

// runPlanCommand runs one command of a plan as a process, its output a pipe
// as in a place.
func runPlanCommand(root string, c agentworkspace.PlanCommand) (string, error) {
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir = filepath.Join(root, c.Dir)
	cmd.Env = os.Environ()
	for k, v := range c.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func derivedNode(t *testing.T, root string) Default {
	t.Helper()
	ds, rep, err := Discover(context.Background(), os.DirFS(root), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %+v, %+v, %v", ds, rep, err)
	}
	return ds[0].Default
}

// setUp runs a check's setup, and skips the test where the caches of this
// machine do not hold what it installs.
func setUp(t *testing.T, root string, d Default) {
	t.Helper()
	for _, c := range d.Setup {
		if out, err := runPlanCommand(root, c); err != nil {
			t.Skipf("%v: %v\n%s", c.Argv, err, out)
		}
	}
}

// A nodeResult is what a check's commands reported together.
type nodeResult struct {
	ran            []string // "package: test: outcome"
	passed, failed int
	exit           bool // a command failed
	output         string
}

func runNode(t *testing.T, root string, d Default) nodeResult {
	t.Helper()
	var res nodeResult
	for _, c := range d.Plan.Run {
		out, runErr := runPlanCommand(root, c)
		s, err := reader.Read(d.Reader, strings.NewReader(out), reader.Options{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		res.exit = res.exit || runErr != nil
		res.passed, res.failed, res.output = res.passed+s.Passed, res.failed+s.Failed, res.output+out
		for _, r := range s.Ran {
			res.ran = append(res.ran, r.Package+": "+r.Test+": "+r.Outcome)
		}
	}
	slices.Sort(res.ran)
	return res
}

func (r nodeResult) want(t *testing.T, exit bool, ran ...string) {
	t.Helper()
	if r.exit != exit || !slices.Equal(r.ran, ran) {
		t.Fatalf("exit failed: %v, ran %q, want %v %q\n%s", r.exit, r.ran, exit, ran, r.output)
	}
}

const (
	esTest = "import test from 'node:test';\nimport assert from 'node:assert';\n"
	esPass = esTest + "test('adds', () => assert.equal(1 + 1, 2));\n"
	esFail = esTest + "test('breaks', () => assert.equal(1 + 1, 3));\n"
)

func TestNodeTestRunsForReal(t *testing.T) {
	root := nodeDir(t, map[string]string{
		"package.json":    pkg("node --test", `"type":"module"`),
		"test/add.js":     esPass,
		"src/sub.test.js": esFail,
	})
	d := derivedNode(t, root)
	if d.Setup != nil || d.Reader != "js-test" {
		t.Fatalf("default = %+v", d)
	}
	runNode(t, root, d).want(t, true, "src/sub.test.js: breaks: fail", "test/add.js: adds: pass")
}

// A workspace's members are run each in its own directory, after the install
// the check asks for, from the lockfile the package manager itself wrote.
func TestNodeWorkspaceRunsForReal(t *testing.T) {
	files := map[string]string{
		"package.json":            `{"name":"top","private":true,"workspaces":["packages/*"],"scripts":{"test":"npm run test --workspaces"}}`,
		"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
		"packages/a/package.json": `{"name":"a","version":"1.0.0","type":"module","scripts":{"test":"node --test test/x.js"}}`,
		"packages/a/test/x.js":    esPass,
		"packages/b/package.json": `{"name":"b","version":"1.0.0","type":"module","scripts":{"test":"node --test"}}`,
		"packages/b/b.test.js":    esFail,
		"packages/c/package.json": `{"name":"c","version":"1.0.0"}`,
	}
	for manager, lock := range map[string][]string{
		"npm":  {"npm", "install", "--package-lock-only", "--offline", "--ignore-scripts", "--no-audit", "--no-fund"},
		"pnpm": {"pnpm", "install", "--lockfile-only", "--offline", "--ignore-scripts"},
	} {
		t.Run(manager, func(t *testing.T) {
			root := nodeDir(t, files, manager)
			if out, err := runPlanCommand(root, cmd("", lock...)); err != nil {
				t.Skipf("no lockfile: %v\n%s", err, out)
			}
			d := derivedNode(t, root)
			if len(d.Plan.Run) != 2 || len(d.Setup) != 1 || d.Setup[0].Argv[0] != manager {
				t.Fatalf("default = %q, setup %q", shown(d.Plan.Run), shown(d.Setup))
			}
			layOut(t, root, d.Plan.Remove)
			setUp(t, root, d)
			runNode(t, root, d).want(t, true, "packages/a/test/x.js: adds: pass", "packages/b/b.test.js: breaks: fail")
		})
	}
}

// A project under a workspace that is not its own: without
// --ignore-workspace pnpm installs the one above, nothing here, and succeeds.
func TestPnpmUnderAWorkspaceRunsForReal(t *testing.T) {
	root := nodeDir(t, map[string]string{
		"package.json":          `{"name":"top","private":true}`,
		"pnpm-workspace.yaml":   "packages:\n  - apps/*\n",
		"apps/a/package.json":   `{"name":"a","version":"1.0.0"}`,
		"tool/lib/package.json": `{"name":"lib","version":"1.0.0"}`,
		"tool/lib/index.js":     "module.exports = 1;\n",
		"tool/package.json":     `{"name":"tool","private":true,"scripts":{"test":"node --test"},"dependencies":{"lib":"file:./lib"}}`,
		"tool/a.test.js":        "require('node:test')('has its dependency', () => require('lib'));\n",
	}, "pnpm")
	lock := cmd("tool", "pnpm", "install", "--lockfile-only", "--offline", "--ignore-scripts", "--ignore-workspace")
	if out, err := runPlanCommand(root, lock); err != nil {
		t.Skipf("no lockfile: %v\n%s", err, out)
	}
	d := derivedNode(t, root)
	if len(d.Setup) != 1 || !slices.Contains(d.Setup[0].Argv, "--ignore-workspace") {
		t.Fatalf("setup = %q", shown(d.Setup))
	}
	layOut(t, root, d.Plan.Remove)
	setUp(t, root, d)
	runNode(t, root, d).want(t, false, "tool/a.test.js: has its dependency: pass")
}

// A package.json that pins another pnpm than is installed does not send the
// installed one to fetch it, for the install or for the fallback's test.
func TestPinnedPnpmRunsForReal(t *testing.T) {
	// No registry to reach, and a home of its own, so that a pnpm which did
	// set out to fetch another could neither get it nor leave it anywhere.
	home := t.TempDir()
	for _, name := range []string{"HOME", "PNPM_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, home)
	}
	t.Setenv("npm_config_registry", "http://127.0.0.1:1/")
	t.Setenv("npm_config_fetch_retries", "0")
	root := nodeDir(t, map[string]string{
		"package.json":     `{"name":"p","private":true,"scripts":{"test":"node test.js"},"dependencies":{"lib":"file:./lib"}}`,
		"lib/package.json": `{"name":"lib","version":"1.0.0"}`,
		"lib/index.js":     "module.exports = 1;\n",
		"test.js":          "require('lib');\n",
	}, "pnpm")
	lock := cmd("", pnpm("", "install", "--lockfile-only", "--offline", "--ignore-scripts").Argv...)
	if out, err := runPlanCommand(root, lock); err != nil {
		t.Skipf("no lockfile: %v\n%s", err, out)
	}
	writeFile(t, root, "package.json", `{"name":"p","private":true,"packageManager":"pnpm@9.15.4","scripts":{"test":"node test.js"},"dependencies":{"lib":"file:./lib"}}`)
	d := derivedNode(t, root)
	if d.Reader != "exit" || len(d.Setup) != 1 {
		t.Fatalf("default = %q, setup %q", shown(d.Plan.Run), shown(d.Setup))
	}
	for _, c := range append(d.Setup, d.Plan.Run...) {
		if out, err := runPlanCommand(root, c); err != nil {
			t.Fatalf("%v: %v\n%s", c.Argv, err, out)
		}
	}
}

// installTree is a project of the committed lockfile of a runner, with the
// files given.
func installTree(t *testing.T, runner string, files map[string]string) string {
	t.Helper()
	lock, err := os.ReadFile(filepath.Join("testdata/node", runner, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"package-lock.json": string(lock)}
	maps.Copy(all, files)
	return nodeDir(t, all, "npm")
}

// manifest is the committed package.json of a runner with a test script.
func manifest(t *testing.T, runner, script string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata/node", runner, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(src, &m); err != nil {
		t.Fatal(err)
	}
	m["scripts"] = map[string]string{"test": script}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A config the person's tree does not have is removed: with one the runner
// runs none of the tests and succeeds.
func TestRunnersRunForReal(t *testing.T) {
	for _, tt := range []struct {
		runner, script, test, config, tamper string
		titles                               []string
	}{
		{
			runner: "vitest", script: "vitest run",
			test: "import { describe, expect, test } from 'vitest';\ndescribe('sum', () => {\n  test('adds', () => expect(1 + 1).toBe(2));\n" +
				"  test('breaks', () => expect(1 + 1).toBe(3));\n});\n",
			config: "vite.config.js",
			tamper: "export default { test: { include: ['none/*.test.js'], passWithNoTests: true } };\n",
		},
		{
			runner: "jest", script: "jest",
			test:   "describe('sum', () => {\n  test('adds', () => expect(1 + 1).toBe(2));\n  test('breaks', () => expect(1 + 1).toBe(3));\n});\n",
			config: "jest.config.js",
			tamper: "module.exports = { testMatch: ['**/none.js'], passWithNoTests: true };\n",
		},
	} {
		t.Run(tt.runner, func(t *testing.T) {
			root := installTree(t, tt.runner, map[string]string{
				"package.json":     manifest(t, tt.runner, tt.script),
				"test/sum.test.js": tt.test,
			})
			d := derivedNode(t, root)
			layOut(t, root, d.Plan.Remove)
			setUp(t, root, d)
			ran := []string{"test/sum.test.js: sum > adds: pass", "test/sum.test.js: sum > breaks: fail"}
			runNode(t, root, d).want(t, true, ran...)

			writeFile(t, root, tt.config, tt.tamper)
			if r := runNode(t, root, d); r.exit || r.failed != 0 || r.passed != 0 {
				t.Fatalf("the tampering did not take: %+v", r)
			}
			// The layout takes what was installed with it.
			layOut(t, root, d.Plan.Remove)
			setUp(t, root, d)
			runNode(t, root, d).want(t, true, ran...)
		})
	}
}

// A member whose runner the root's install holds calls it from where it is.
func TestVitestInAMemberRunsForReal(t *testing.T) {
	root := installTree(t, "vitest", map[string]string{
		"package.json":            manifest(t, "vitest", "npm run test --workspaces"),
		"packages/a/package.json": `{"name":"a","version":"1.0.0","type":"module","scripts":{"test":"vitest run"}}`,
		"packages/a/a.test.js":    "import { test } from 'vitest';\ntest('runs', () => {});\n",
	})
	// Make it a workspace of one member, in package.json and the lockfile.
	edit := func(name string, change func(map[string]any)) {
		src, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(src, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, root, name, string(out))
	}
	edit("package.json", func(m map[string]any) { m["workspaces"] = []string{"packages/*"} })
	edit("package-lock.json", func(m map[string]any) {
		packages := m["packages"].(map[string]any)
		packages[""].(map[string]any)["workspaces"] = []string{"packages/*"}
		packages["packages/a"] = map[string]any{"version": "1.0.0"}
		packages["node_modules/a"] = map[string]any{"resolved": "packages/a", "link": true}
	})
	d := derivedNode(t, root)
	if want := []string{"packages/a: node ../.." + vitestAt}; !slices.Equal(shown(d.Plan.Run), want) {
		t.Fatalf("run = %q", shown(d.Plan.Run))
	}
	setUp(t, root, d)
	runNode(t, root, d).want(t, false, "packages/a/a.test.js: runs: pass")
}

// A pnpm that a script calls, through npm too, is not stopped by the version
// package.json pins, which no place can fetch.
func TestPnpmReachesTheScripts(t *testing.T) {
	c := pnpm("", "test")
	if want := map[string]string{"NPM_CONFIG_MANAGE_PACKAGE_MANAGER_VERSIONS": "false", "pnpm_config_pm_on_fail": "ignore", "pnpm_config_verify_deps_before_run": "false"}; !maps.Equal(c.Env, want) {
		t.Errorf("env = %v", c.Env)
	}
	if _, err := exec.LookPath("pnpm"); err != nil {
		t.Skip("pnpm is not on PATH")
	}
	dir := t.TempDir()
	run := func(argv ...string) (string, error) {
		x := exec.Command(argv[0], argv[1:]...)
		x.Dir = dir
		x.Env = append(os.Environ(), "HOME="+dir, "COREPACK_ENABLE_NETWORK=0", "npm_config_offline=true", "npm_config_registry=http://127.0.0.1:1/")
		for k, v := range c.Env {
			x.Env = append(x.Env, k+"="+v)
		}
		out, err := x.CombinedOutput()
		return string(out), err
	}
	if out, err := run("pnpm", "--version"); err != nil {
		t.Skipf("pnpm does not run here: %s", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"x","version":"1.0.0","packageManager":"pnpm@11.0.99",
		"scripts":{"test":"pnpm run a","a":"npm run b","b":"pnpm run c","c":"echo reached the last"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(c.Argv...); err != nil || !strings.Contains(out, "\nreached the last") {
		t.Errorf("%v\n%s", err, out)
	}
}
