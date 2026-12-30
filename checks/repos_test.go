package checks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentworkspace"
)

// insideARepo is checkout's rule (validatePlan) for a literal or dir/**
// pattern of a plan: the path it is anchored at lies in a repository of the
// place, "" being one at the location itself. A plan with a pattern that does
// not is refused whole.
func insideARepo(anchor string, repos []string) bool {
	return slices.ContainsFunc(repos, func(r string) bool {
		return r == "" || anchor == r || strings.HasPrefix(anchor, r+"/")
	})
}

func TestPlansNameNothingOutsideTheRepositories(t *testing.T) {
	// What each check removes, level by level.
	goWork := func(at ...string) []string {
		var out []string
		for _, d := range at {
			out = append(out, d+"go.work", d+"go.work.sum")
		}
		return out
	}
	vendor := func(d string) []string { return []string{d + "vendor", d + "vendor/**"} }
	settings := func(d string) []string {
		return []string{d + ".cargo", d + ".cargo/config.toml", d + ".cargo/config", d + "rust-toolchain.toml", d + "rust-toolchain"}
	}
	above := func(d string) []string { return append(settings(d), d+"Cargo.toml", d+"Cargo.lock") }
	target := func(d string) []string { return []string{d + "target", d + "target/**"} }

	tests := []struct {
		name  string
		files map[string]string
		repos []string
		// remove and manifests are by check name; lacks are manifests no
		// check may name.
		remove    map[string][]string
		manifests map[string][]string
		lacks     []string
	}{
		{
			name: "several repositories",
			files: map[string]string{
				"a/.git/HEAD": "", "b/.git/HEAD": "",
				"a/x.go": "", "a/go.mod": "", "a/Cargo.toml": "",
				"b/svc/x.go": "", "b/svc/go.mod": "", "b/go.work": "",
				// One build script at the repository's top, one above it.
				"b/svc/Cargo.toml":   rustPackage("s", "build = \"../gen.rs\"\n[workspace]\nmembers = [\"m\"]\n"),
				"b/svc/m/Cargo.toml": rustPackage("m", "build = \"../../../gen.rs\"\n"),
				// In no repository: nothing of these is in a run.
				"go.work": "", "Cargo.lock": "", ".cargo/config.toml": "",
			},
			repos: []string{"a", "b"},
			remove: map[string][]string{
				"go-test-a":       slices.Concat(goWork("a/"), vendor("a/")),
				"go-test-b-svc":   slices.Concat([]string{"b/svc/go.work", "b/svc/go.work.sum", "b/go.work.sum"}, vendor("b/svc/")),
				"rust-test-a":     slices.Concat(settings("a/"), target("a/")),
				"rust-test-b-svc": slices.Concat(settings("b/svc/"), above("b/"), target("b/svc/")),
			},
			manifests: map[string][]string{"go-test-b-svc": {"b/go.work"}, "rust-test-b-svc": {"b/gen.rs"}},
			lacks:     []string{"go.work", "Cargo.lock", ".cargo/config.toml", "gen.rs"},
		},
		{
			name:  "a project in a sub directory of a repository",
			files: map[string]string{".git/HEAD": "", "x/y/go.mod": "", "x/y/Cargo.toml": ""},
			repos: []string{""},
			remove: map[string][]string{
				"go-test-x-y":   slices.Concat(goWork("x/y/", "x/", ""), vendor("x/y/")),
				"rust-test-x-y": slices.Concat(settings("x/y/"), above("x/"), above(""), target("x/y/")),
			},
		},
		{
			// The outer repository holds the clone's files too.
			name:  "a clone inside a repository",
			files: map[string]string{".git/HEAD": "", "x/.git/HEAD": "", "x/go.mod": "", "x/Cargo.toml": ""},
			repos: []string{""},
			remove: map[string][]string{
				"go-test-x":   slices.Concat(goWork("x/", ""), vendor("x/")),
				"rust-test-x": slices.Concat(settings("x/"), above(""), target("x/")),
			},
		},
		{
			name:  ".git as a file",
			files: map[string]string{"r/.git": "gitdir: elsewhere\n", "r/p/go.mod": "", "r/p/Cargo.toml": ""},
			repos: []string{"r"},
			remove: map[string][]string{
				"go-test-r-p":   slices.Concat(goWork("r/p/", "r/"), vendor("r/p/")),
				"rust-test-r-p": slices.Concat(settings("r/p/"), above("r/"), target("r/p/")),
			},
		},
		{
			// A tree without git, or one that does not show it: the location
			// is taken to be the repository.
			name:  "no .git",
			files: map[string]string{"x/y/go.mod": "", "x/y/Cargo.toml": ""},
			repos: []string{""},
			remove: map[string][]string{
				"go-test-x-y":   slices.Concat(goWork(""), vendor("x/y/")),
				"rust-test-x-y": slices.Concat(settings("x/y/"), above("x/"), above(""), target("x/y/")),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, _, err := Discover(context.Background(), mapTree(tt.files), Options{Kinds: []string{"test"}})
			if err != nil || len(ds) != len(tt.remove) {
				t.Fatalf("checks = %s, %v", names(ds), err)
			}
			for _, d := range ds {
				p := d.Default.Plan
				if !slices.Equal(p.Remove, tt.remove[d.Name]) {
					t.Errorf("%s: remove = %v\nwant %v", d.Name, p.Remove, tt.remove[d.Name])
				}
				for _, pattern := range p.Remove {
					rp, err := agentworkspace.ParseRestore(pattern)
					if err != nil {
						t.Fatal(err)
					}
					if anchor, ok := rp.Anchor(); ok && !insideARepo(anchor, tt.repos) {
						t.Errorf("%s: a plan with %q is refused", d.Name, pattern)
					}
				}
				for _, m := range tt.manifests[d.Name] {
					if !slices.Contains(d.Default.Manifests, m) {
						t.Errorf("%s: manifests %v lack %s", d.Name, d.Default.Manifests, m)
					}
				}
				for _, m := range tt.lacks {
					if slices.Contains(d.Default.Manifests, m) {
						t.Errorf("%s: names %s, which no run holds", d.Name, m)
					}
				}
			}
		})
	}
}
