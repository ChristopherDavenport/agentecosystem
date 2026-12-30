package checks

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// built is a package.json of a member with an entry in dist and a build.
func built(name string, deps ...string) string {
	more := []string{`"version":"1.0.0"`, `"type":"module"`, `"exports":{".":{"types":"./dist/index.d.ts","default":"./dist/index.js"}}`}
	if len(deps) > 0 {
		for i, d := range deps {
			deps[i] = `"` + d + `":"*"`
		}
		more = append(more, `"dependencies":{`+strings.Join(deps, ",")+`}`)
	}
	return `{"name":"` + name + `","scripts":{"build":"tsc","test":"vitest run"},` + strings.Join(more, ",") + "}"
}

func TestNodeBuilds(t *testing.T) {
	lock := func(members ...string) string { return npmLock(append(members, "node_modules/vitest")...) }
	npm := func(dirs ...string) []string {
		var out []string
		for _, d := range dirs {
			out = append(out, d+": npm run build")
		}
		return out
	}
	tests := []struct {
		name  string
		files map[string]string
		build []string
		notes []string
	}{
		{
			// The members that are imported, those depended on first; the
			// ones nothing depends on are not built.
			name: "what tested members depend on",
			files: map[string]string{
				".gitignore":                 "node_modules/\ndist/\n",
				"package.json":               pkg("pnpm -r test"),
				"pnpm-lock.yaml":             pnpmLock(map[string]string{".": "vitest", "app": "", "client": "", "core": "", "wiki": "", "other": ""}),
				"app/package.json":           built("app", "core"),
				"core/package.json":          built("core", "client", "wiki", "left-pad"),
				"wiki/package.json":          built("wiki", "client"),
				"client/package.json":        built("client"),
				"other/package.json":         built("other"),
				"client/dist/index.js":       "stale",
				"client/dist/index.d.ts":     "",
				"wiki/dist/index.js":         "",
				"wiki/dist/index.d.ts":       "",
				"node_modules/left-pad/x.js": "",
			},
			build: []string{"client: " + pnpmAs + " run build", "wiki: " + pnpmAs + " run build", "core: " + pnpmAs + " run build"},
		},
		{
			name: "every member for a root that is run",
			files: map[string]string{
				"package.json":      pkg("vitest run", `"workspaces":["*"]`),
				"package-lock.json": lock("a", "b", "src", "theme", "types", "bare"),
				"a/package.json":    built("a", "b"),
				"b/package.json":    built("b"),
				// Entries that are the source, or files the tree holds, or
				// types alone, need no build.
				"src/package.json":   `{"name":"src","main":"./index.ts","scripts":{"build":"tsc"}}`,
				"src/index.ts":       "",
				"theme/package.json": `{"name":"theme","exports":{"./a.css":"./css/a.css","./package.json":"./package.json"},"scripts":{"build":"x"}}`,
				"theme/css/a.css":    "",
				"types/package.json": `{"name":"types","types":"./dist/index.d.ts","exports":{".":{"types":"./dist/index.d.ts"}},"scripts":{"build":"tsc"}}`,
				"bare/package.json":  `{"name":"bare","main":"index","scripts":{"build":"tsc"}}`,
				"bare/index.js":      "",
			},
			build: npm("b", "a"),
		},
		{
			name: "what a build wrote, where git ignores it, is built again",
			files: map[string]string{
				".gitignore":         "dist/\n!keep/dist/\n",
				"package.json":       pkg("vitest run", `"workspaces":["*"]`),
				"package-lock.json":  lock("keep", "old", "lib"),
				"keep/package.json":  built("keep"),
				"keep/dist/index.js": "",
				"old/package.json":   built("old"),
				"old/dist/index.js":  "",
				"lib/package.json":   `{"name":"l","main":"./lib/main.js","scripts":{"build":"x"}}`,
				"lib/lib/main.js":    "",
			},
			build: npm("old"),
		},
		{
			name: "patterns, lists and conditions",
			files: map[string]string{
				"package.json":      pkg("vitest run", `"workspaces":["*"]`),
				"package-lock.json": lock("main", "many", "other", "star"),
				// "exports" is all that is read where there is one.
				"main/package.json":  `{"name":"m","main":"./dist/x.js","exports":{".":"./index.js"},"scripts":{"build":"x"}}`,
				"main/index.js":      "",
				"many/package.json":  `{"name":"n","exports":{".":[{"node":{"import":"./out/a.js"}},"./b.js"]},"scripts":{"build":"x"}}`,
				"many/b.js":          "",
				"other/package.json": `{"name":"o","exports":{".":{"custom":"./dist/x.js","default":"./x.js"},"./t":"./dist/x.d.ts","./up":"./../x"},"scripts":{"build":"x"}}`,
				"other/x.js":         "",
				"star/package.json":  `{"name":"s","exports":{"./*":"./dist/*.js"},"scripts":{"build":"x"}}`,
			},
			build: npm("many", "star"),
		},
		{
			name: "an entry nothing makes",
			files: map[string]string{
				"package.json":      pkg("vitest run", `"workspaces":["*"]`),
				"package-lock.json": lock("a"),
				"a/package.json":    `{"name":"a","main":"./dist/gone.js"}`,
			},
			notes: []string{`the entry "./dist/gone.js" of "a" is not in the tree, and it has no build script`},
		},
		{
			name: "members that depend on each other",
			files: map[string]string{
				"package.json":      pkg("vitest run", `"workspaces":["*"]`),
				"package-lock.json": lock("z", "a", "top"),
				"z/package.json":    built("z", "a"),
				"a/package.json":    built("a", "z"),
				"top/package.json":  built("top", "z"),
			},
			build: npm("a", "z", "top"),
			notes: []string{"depend on each other"},
		},
		{
			name: "the root's own pretest, and no member's build",
			files: map[string]string{
				"package.json":      pkg("vitest run", `"workspaces":["a"]`),
				"package-lock.json": lock("a"),
				"a/package.json":    built("a"),
			},
			build: npm("a"),
		},
		{
			name: "a root with a pretest",
			files: map[string]string{
				"package.json":      `{"scripts":{"pretest":"npm run build","test":"vitest run","posttest":"x","prepare":"husky"},"workspaces":["a"]}`,
				"package-lock.json": lock("a"),
				"a/package.json":    built("a"),
			},
			build: []string{": npm run pretest"},
			notes: []string{"the prepare script of the root is not run"},
		},
		{
			name: "the pretest of each package that is run, after the builds",
			files: map[string]string{
				"package.json":      pkg("npm test -ws", `"workspaces":["*"]`),
				"package-lock.json": lock("a", "b", "c"),
				"a/package.json":    `{"name":"a","scripts":{"pretest":"x","test":"vitest run"},"dependencies":{"b":"*"}}`,
				"b/package.json":    `{"name":"b","main":"dist/i.js","scripts":{"build":"x"}}`,
				"c/package.json":    `{"name":"c","scripts":{"pretest":"x"}}`,
			},
			build: []string{"b: npm run build", "a: npm run pretest"},
		},
		{
			// npm test runs the root's pretest itself.
			name: "the fallback",
			files: map[string]string{
				"package.json":      `{"scripts":{"test":"turbo test"},"workspaces":["a"]}`,
				"package-lock.json": lock("a"),
				"a/package.json":    strings.Replace(built("a"), "vitest run", "tsc && vitest run", 1),
			},
			build: npm("a"),
		},
		{
			name: "the fallback with a pretest",
			files: map[string]string{
				"package.json":      `{"scripts":{"pretest":"make","test":"turbo test"},"workspaces":["a"]}`,
				"package-lock.json": lock("a"),
				"a/package.json":    strings.Replace(built("a"), "vitest run", "tsc && vitest run", 1),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, rep, err := Discover(context.Background(), mapTree(tt.files), Options{Enabled: []string{"typescript"}})
			if err != nil || len(ds) != 1 {
				t.Fatalf("checks = %s, %+v, %v", names(ds), rep, err)
			}
			d := ds[0].Default
			if got := shown(d.Plan.Build); !slices.Equal(got, tt.build) {
				t.Errorf("build = %q, want %q", got, tt.build)
			}
			if want := map[bool]int{true: 1200, false: 600}[len(tt.build) > 0]; d.Plan.TimeoutSeconds != want {
				t.Errorf("timeout = %d", d.Plan.TimeoutSeconds)
			}
			notes := strings.Join(ds[0].Notes, "\n")
			for _, n := range tt.notes {
				if !strings.Contains(notes, n) {
					t.Errorf("notes = %q, lack %q", ds[0].Notes, n)
				}
			}
			if strings.Contains(notes, "pretest") || strings.Contains(notes, "posttest") {
				t.Errorf("notes = %q", ds[0].Notes)
			}
			if err := d.Plan.Check(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestIgnored(t *testing.T) {
	tree := newNodeTree(mapTree(map[string]string{
		"r/.gitignore":        "# c\n\ndist/\n/top.js\n*.log\n!keep.log\nsub/gen\n**/deep/**\nfile-only/\n[ab].tmp\n",
		"r/p/.gitignore":      "!dist/\nlocal.js\n",
		"r/.git/info/exclude": "excluded.js\n",
		"r/q/.gitignore":      "!x.log\n",
		"r/file-only":         "",
		"r/p/dist/a.js":       "",
		"r/dist/a.js":         "",
		"r/sub/gen/a.js":      "",
		"r/x/sub/gen/a.js":    "",
		"r/x/top.js":          "",
		"r/a/deep/b/c.js":     "",
		"r/dist/keep.log":     "",
		"other/dist/a.js":     "",
	}))
	for name, want := range map[string]bool{
		"r/dist/a.js": true, "r/p/dist/a.js": false, "r/top.js": true, "r/x/top.js": false, "r/a.log": true, "r/x/y/a.log": true,
		"r/keep.log": false, "r/sub/gen/a.js": true, "r/x/sub/gen/a.js": false, "r/a/deep/b/c.js": true, "r/p/local.js": true,
		"r/local.js": false, "r/excluded.js": true, "r/file-only": false, "r/a.tmp": true, "r/c.tmp": false,
		// What is in an ignored directory is not taken back.
		"r/dist/keep.log": true, "r/q/x.log": false, "other/dist/a.js": false,
	} {
		if got := tree.ignored("r", name); got != want {
			t.Errorf("ignored(%s) = %v", name, got)
		}
	}
}

// A member that is imported through what its build writes is built from the
// source the run has: a fault in it fails the check of one that depends on it.
func TestBuiltMemberRunsForReal(t *testing.T) {
	files := map[string]string{
		".gitignore":          "node_modules/\ndist/\n",
		"package.json":        `{"name":"top","private":true,"workspaces":["packages/*"],"scripts":{"test":"npm run test --workspaces --if-present"}}`,
		"pnpm-workspace.yaml": "packages:\n  - packages/*\n",
		"packages/lib/package.json": `{"name":"lib","version":"1.0.0","type":"module","exports":{".":{"default":"./dist/index.js"}},` +
			`"scripts":{"build":"node build.js"}}`,
		"packages/lib/build.js":     "import { cpSync } from 'node:fs';\ncpSync('src', 'dist', { recursive: true });\n",
		"packages/lib/src/index.js": "export const two = 2;\n",
		"packages/app/package.json": `{"name":"app","version":"1.0.0","type":"module","scripts":{"test":"node --test"},"dependencies":{"lib":"1.0.0"}}`,
		"packages/app/a.test.js": "import test from 'node:test';\nimport assert from 'node:assert';\nimport { two } from 'lib';\n" +
			"test('two', () => assert.equal(two, 2));\n",
	}
	for manager, lock := range map[string][]string{
		"npm":  {"npm", "install", "--package-lock-only", "--offline", "--ignore-scripts", "--no-audit", "--no-fund"},
		"pnpm": pnpm("", "install", "--lockfile-only", "--offline", "--ignore-scripts").Argv,
	} {
		t.Run(manager, func(t *testing.T) {
			these := maps.Clone(files)
			if manager == "pnpm" {
				these["packages/app/package.json"] = strings.Replace(these["packages/app/package.json"], `"lib":"1.0.0"`, `"lib":"workspace:*"`, 1)
			}
			root := nodeDir(t, these, manager)
			if out, err := runPlanCommand(root, cmd("", lock...)); err != nil {
				t.Skipf("no lockfile: %v\n%s", err, out)
			}
			d := derivedNode(t, root)
			if len(d.Plan.Build) != 1 || d.Plan.Build[0].Dir != "packages/lib" {
				t.Fatalf("build = %q", shown(d.Plan.Build))
			}
			setUp(t, root, d)
			build := func() {
				for _, c := range d.Plan.Build {
					if out, err := runPlanCommand(root, c); err != nil {
						t.Fatalf("%v: %v\n%s", c.Argv, err, out)
					}
				}
			}
			build()
			runNode(t, root, d).want(t, false, "packages/app/a.test.js: two: pass")
			writeFile(t, root, "packages/lib/src/index.js", "export const two = 3;\n")
			build()
			runNode(t, root, d).want(t, true, "packages/app/a.test.js: two: fail")
		})
	}
}
