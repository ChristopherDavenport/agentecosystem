package agentecosystem_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	workspace "github.com/ChristopherDavenport/agentworkspace"
	"github.com/ChristopherDavenport/agentworkspace/ecosystem"
	"github.com/ChristopherDavenport/agentworkspace/fetch"
)

// script writes a shell script named name under dir, which is made, and returns
// its path. The body is the script's lines after the #!/bin/sh line.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// skipWithoutShell skips the tests that run a real script, on a system with no
// POSIX shell.
func skipWithoutShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts are POSIX shell")
	}
}

// pnpmCache is the shipped pnpm entry's cache named name.
func pnpmCache(t *testing.T, name string) ecosystem.Cache {
	t.Helper()
	for _, c := range shipped(t)["pnpm"].Caches() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("the pnpm entry has no cache %q", name)
	return ecosystem.Cache{}
}

// TestShippedPnpmMetadataCache holds pnpm's metadata cache to what an offline
// resolution needs: shared and an overlay as the store is, named by the variable
// pnpm reads, with its metadata files replaced by a fetch's, and a fetch that
// writes its own into the staging directory the cache is taken from.
func TestShippedPnpmMetadataCache(t *testing.T) {
	c := pnpmCache(t, "metadata")
	if c.Access != ecosystem.Shared || !c.Overlay || c.ReadRoot || c.Under != "" || c.Env != "npm_config_cache_dir" {
		t.Errorf("metadata cache = %+v, want shared, an overlay, npm_config_cache_dir", c)
	}
	if want := []string{"metadata*/**", "v*/metadata*/**"}; !slices.Equal(c.Replace, want) {
		t.Errorf("replace = %v, want %v", c.Replace, want)
	}
	req, err := shipped(t)["pnpm"].Dependencies(".", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Env["npm_config_cache_dir"]; got != "{staging}/metadata" {
		t.Errorf("fetch env npm_config_cache_dir = %q, want {staging}/metadata", got)
	}
	if !slices.Contains(req.Caches, "metadata") {
		t.Errorf("fetch caches = %v, want metadata among them", req.Caches)
	}
}

// TestShippedPnpmMetadataDir runs the metadata cache's command as the resolver
// does, over a pnpm that answers config get as pnpm does: undefined when nothing
// sets cache-dir, and a set value as written, ~ included.
func TestShippedPnpmMetadataDir(t *testing.T) {
	skipWithoutShell(t)
	home := t.TempDir()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		// pnpm is the body of the pnpm script; "" leaves pnpm off the PATH.
		pnpm    string
		uname   string
		environ []string
		want    string // "" wants ErrCacheCommand
	}{
		{name: "nothing set, Linux", pnpm: "echo undefined", uname: "Linux", want: home + "/.cache/pnpm"},
		{name: "nothing set, macOS", pnpm: "echo undefined", uname: "Darwin", want: home + "/Library/Caches/pnpm"},
		{name: "nothing set, no output", pnpm: ":", uname: "Linux", want: home + "/.cache/pnpm"},
		{name: "XDG_CACHE_HOME, Linux", pnpm: "echo undefined", uname: "Linux", environ: []string{"XDG_CACHE_HOME=" + home + "/x"}, want: home + "/x/pnpm"},
		{name: "XDG_CACHE_HOME, macOS", pnpm: "echo undefined", uname: "Darwin", environ: []string{"XDG_CACHE_HOME=" + home + "/x"}, want: home + "/x/pnpm"},
		{name: "set", pnpm: "echo /srv/pnpm-cache", uname: "Linux", want: "/srv/pnpm-cache"},
		{name: "set under ~", pnpm: "echo '~/my cache'", uname: "Linux", want: home + "/my cache"},
		{name: "set by the variable", pnpm: `echo "$npm_config_cache_dir"`, uname: "Linux", environ: []string{"npm_config_cache_dir=" + home + "/v"}, want: home + "/v"},
		{name: "a warning on stderr", pnpm: "echo ' WARN  Failed to replace env' >&2; echo /srv/c", uname: "Linux", want: "/srv/c"},
		{name: "set to a relative path", pnpm: "echo cache", uname: "Linux"},
		{name: "pnpm fails", pnpm: "exit 1", uname: "Linux"},
		{name: "no pnpm", uname: "Linux"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			script(t, bin, "uname", "echo "+tt.uname)
			// sh alone of the host's, so the host's own pnpm is not on the PATH.
			sh, err := filepath.EvalSymlinks("/bin/sh")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(sh, filepath.Join(bin, "sh")); err != nil {
				t.Fatal(err)
			}
			if tt.pnpm != "" {
				script(t, bin, "pnpm", tt.pnpm)
			}
			loc, err := ecosystem.ResolveCacheDir(context.Background(), pnpmCache(t, "metadata"), ecosystem.ResolveOptions{
				Home: home, Path: bin, Environ: tt.environ,
			})
			if tt.want == "" {
				if !errors.Is(err, ecosystem.ErrCacheCommand) {
					t.Fatalf("got %+v, %v; want ErrCacheCommand", loc, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if loc.Path != tt.want {
				t.Errorf("got %q, want %q", loc.Path, tt.want)
			}
		})
	}
}

// TestShippedPnpmSettingsHaveBothNames holds every setting the pnpm entry gives
// through an environment variable to both names: pnpm 10 and earlier read
// npm_config_*, pnpm 11 and later only pnpm_config_*.
func TestShippedPnpmSettingsHaveBothNames(t *testing.T) {
	e := shipped(t)["pnpm"]
	req, err := e.Dependencies(".", nil)
	if err != nil {
		t.Fatal(err)
	}
	for what, env := range map[string]map[string]string{"offline": e.Offline(), "fetch": req.Env} {
		found := 0
		for k, v := range env {
			name, ok := strings.CutPrefix(k, "npm_config_")
			if !ok {
				continue
			}
			found++
			if got, ok := env["pnpm_config_"+name]; !ok || got != v {
				t.Errorf("%s env: %s=%q, but pnpm_config_%s = %q (set %v)", what, k, v, name, got, ok)
			}
		}
		if found == 0 {
			t.Errorf("%s env holds no npm_config_ variable: %v", what, env)
		}
	}
}

// TestShippedPnpmCommandsHoldTheProjectOff holds every command of a pnpm fetch,
// and every one after it, to the flags that keep the project's files from having
// pnpm run its code: no scripts, no pnpmfile, and no other pnpm than the image's,
// whichever packageManager names (manage-package-manager-versions is pnpm 10's
// setting, pm-on-fail pnpm 11's). Variables are not enough: the project's
// pnpm-workspace.yaml, which the fetch is given, overrides them.
func TestShippedPnpmCommandsHoldTheProjectOff(t *testing.T) {
	flags := []string{
		"--ignore-scripts", "--ignore-pnpmfile",
		"--config.manage-package-manager-versions=false", "--config.pm-on-fail=ignore",
	}
	e := shipped(t)["pnpm"]
	cmds := e.AfterFetch()
	for _, add := range [][]string{nil, {"left-pad"}} {
		req, err := e.Dependencies(".", add)
		if err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, req.Commands...)
	}
	for _, cmd := range cmds {
		// A flag after -- is a package's name.
		if i := slices.Index(cmd, "--"); i >= 0 {
			cmd = cmd[:i]
		}
		for _, f := range flags {
			if !slices.Contains(cmd, f) {
				t.Errorf("%v has no %s", cmd, f)
			}
		}
	}
}

// TestShippedFetchesKeepCorepackFromTheProject holds the npm and pnpm fetches to
// not reading the project's packageManager through a corepack shim.
func TestShippedFetchesKeepCorepackFromTheProject(t *testing.T) {
	for _, name := range []string{"npm", "pnpm"} {
		req, err := shipped(t)[name].Dependencies(".", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := req.Env["COREPACK_ENABLE_PROJECT_SPEC"]; got != "0" {
			t.Errorf("%s fetch env COREPACK_ENABLE_PROJECT_SPEC = %q, want 0", name, got)
		}
	}
}

// TestShippedGoModuleCacheIsAnOverlay holds Go's module cache to the overlay the
// place writes into over the host's copy, which stays read-only and is a read root.
func TestShippedGoModuleCacheIsAnOverlay(t *testing.T) {
	e := shipped(t)["go"]
	var found bool
	for _, c := range e.Caches() {
		if c.Name != "mod" {
			continue
		}
		found = true
		if c.Access != ecosystem.Shared || !c.Overlay || !c.ReadRoot {
			t.Errorf("go mod cache: access %v overlay %v read_root %v, want shared, an overlay and a read root", c.Access, c.Overlay, c.ReadRoot)
		}
	}
	if !found {
		t.Fatal("no mod cache")
	}
	for _, note := range e.Context() {
		if strings.Contains(note, "read-only") {
			t.Errorf("go note still says read-only: %q", note)
		}
	}
	m := ecosystem.Member(e, map[string]string{"mod": "/place/mod", "build": "/place/build"})
	if want := (workspace.Cache{Path: "/place/mod", Access: workspace.AccessOverlay}); !slices.Contains(m.Caches, want) {
		t.Errorf("Member(go) caches = %+v, want %+v", m.Caches, want)
	}
}

// TestShippedNpmCacheReplacesItsIndex holds npm's cache to the index it replaces
// rather than merges, so a brought-back index is not mixed with the old one.
func TestShippedNpmCacheReplacesItsIndex(t *testing.T) {
	var found bool
	for _, c := range shipped(t)["npm"].Caches() {
		if c.Name != "cache" {
			continue
		}
		found = true
		if want := []string{"_cacache/index-v5/**"}; !slices.Equal(c.Replace, want) {
			t.Errorf("npm cache replace = %v, want %v", c.Replace, want)
		}
	}
	if !found {
		t.Fatal("no npm cache")
	}
}

// TestShippedMembersValidate holds each shipped language's made member to
// workspace.Place's rules, with the caches the maker resolves and without.
func TestShippedMembersValidate(t *testing.T) {
	for name, e := range shipped(t) {
		t.Run(name, func(t *testing.T) {
			placed := map[string]string{}
			for _, c := range e.Caches() {
				placed[c.Name] = "/place/" + c.Name
			}
			for label, resolved := range map[string]map[string]string{"resolved": placed, "unresolved": nil} {
				p := workspace.Place{Ecosystems: []workspace.Ecosystem{ecosystem.Member(e, resolved)}}
				if err := p.Validate(); err != nil {
					t.Errorf("%s: Validate: %v", label, err)
				}
			}
		})
	}
}

// TestShippedCargoMember holds the cargo member to what the entry states and the
// maker resolves: its two caches in the place under the CARGO_HOME the maker
// gives, both overlays, the variables it sets, its offline flag and its
// after-fetch step, and no warm flag, which is observed. Without the resolved
// places it states no cache, since its home is the maker's.
func TestShippedCargoMember(t *testing.T) {
	e := shipped(t)["cargo"]
	resolved := map[string]string{"registry": "/home/dax/.cargo/registry", "git": "/home/dax/.cargo/git"}
	got := ecosystem.Member(e, resolved)
	want := workspace.Ecosystem{
		Name:       "cargo",
		Source:     workspace.SourceMade,
		Env:        []string{"CARGO_HOME", "CARGO_NET_OFFLINE"},
		Offline:    true,
		AfterFetch: "cargo fetch --offline",
		Caches: []workspace.Cache{
			{Path: "/home/dax/.cargo/registry", Access: workspace.AccessOverlay},
			{Path: "/home/dax/.cargo/git", Access: workspace.AccessOverlay},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Member(cargo) =\n %+v\nwant\n %+v", got, want)
	}
	if bare := ecosystem.Member(e, nil); len(bare.Caches) != 0 {
		t.Errorf("Member(cargo, nil) states caches %+v; its home is the maker's", bare.Caches)
	}
}

// replaceMatch reports whether a cache's replace pattern names the slash path
// rel, as agentworkspace's checkout matches it, which does not export its
// matcher: ** matches zero or more elements, any other element matches one by
// path.Match.
func replaceMatch(pattern, rel []string) bool {
	if len(pattern) == 0 {
		return len(rel) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(rel); i++ {
			if replaceMatch(pattern[1:], rel[i:]) {
				return true
			}
		}
		return false
	}
	if len(rel) == 0 {
		return false
	}
	ok, err := path.Match(pattern[0], rel[0])
	return err == nil && ok && replaceMatch(pattern[1:], rel[1:])
}

// TestShippedPnpmMetadataIsReplaced holds the pnpm metadata cache's replace
// patterns to the names pnpm gives: its metadata files, which change when a
// package gets a new version, are taken from the fetch, and everything else it
// keeps in its cache directory is left as the place has it.
func TestShippedPnpmMetadataIsReplaced(t *testing.T) {
	patterns := pnpmCache(t, "metadata").Replace
	for rel, want := range map[string]bool{
		"metadata/registry.npmjs.org/vitest.json":                  true, // pnpm 8 and 9
		"metadata-v1.2/registry.npmjs.org/vitest.json":             true,
		"metadata-v1.3/registry.npmjs.org/vitest.json":             true, // pnpm 9 and 10
		"metadata-v1.3/registry.npmjs.org/@vitest/expect.json":     true,
		"metadata-full-v1.3/registry.npmjs.org/vitest.json":        true,
		"metadata-ff-v1.3/registry.npmjs.org/vitest.json":          true,
		"v11/metadata/https%3A+registry.npmjs.org/vitest.jsonl":    true,
		"v12/metadata/https%3A+registry.npmjs.org/vitest.jsonl":    true, // pnpm 11 and 12
		"v12/metadata-full/registry.npmjs.org/vitest.jsonl":        true,
		"v12/metadata-full-filtered/registry.npmjs.org/a.jsonl":    true,
		"lockfile-verified.jsonl":                                  false,
		"dlx/0123abcd/pkg/node_modules/metadata-v1.3/package.json": false,
		"v12/other/a.json": false,
	} {
		got := slices.ContainsFunc(patterns, func(p string) bool {
			return replaceMatch(strings.Split(p, "/"), strings.Split(rel, "/"))
		})
		if got != want {
			t.Errorf("%q: replaced %v, want %v (patterns %v)", rel, got, want, patterns)
		}
	}
}

// TestAFetchBelowTheRootIsGivenItsOwnLockfile: without it the tool takes the newest
// versions in silence, and the check's install asks for the locked ones.
func TestAFetchBelowTheRootIsGivenItsOwnLockfile(t *testing.T) {
	for name, files := range map[string][]string{
		"cargo": {"Cargo.toml", "Cargo.lock"},
		"go":    {"go.mod", "go.sum", "go.work"},
		"npm":   {"package.json", "package-lock.json"},
		"pnpm":  {"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"},
		"uv":    {"pyproject.toml", "uv.lock"},
	} {
		t.Run(name, func(t *testing.T) {
			project, work := t.TempDir(), t.TempDir()
			for _, dir := range []string{".", "web", "web/app", "other", "[id]"} {
				for _, f := range files {
					writeTree(t, project, path.Join(dir, f), "")
				}
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			req, err := shipped(t)[name].Dependencies("web/app", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fetch.Prepare(root, req, nil, work, fetch.Options{}); err != nil {
				t.Fatal(err)
			}
			lock := files[1]
			for _, f := range append([]string{lock}, files...) {
				for _, dir := range []string{".", "web", "web/app"} {
					if _, err := os.Stat(filepath.Join(work, "input", dir, f)); err != nil {
						t.Errorf("a fetch in web/app is not given %s: %v", path.Join(dir, f), err)
					}
				}
			}
			if !slices.ContainsFunc(req.Back.Whole, func(p string) bool { return p == "web/app/"+lock || p == "**/"+lock }) {
				t.Errorf("a fetch in web/app does not bring its %s back: %q", lock, req.Back.Whole)
			}
			// No pattern can name such a directory, and the fetch still runs.
			req, err = shipped(t)[name].Dependencies("[id]", nil)
			if err == nil {
				err = req.Check()
			}
			if err != nil {
				t.Errorf("a fetch in [id]: %v", err)
			}
		})
	}
}

// TestAPnpmFetchBelowTheRootRefusesItsOwnSettings: what the root's workspace file may not
// have pnpm run, the file of the directory may not either.
func TestAPnpmFetchBelowTheRootRefusesItsOwnSettings(t *testing.T) {
	project := t.TempDir()
	writeTree(t, project, "web/app/package.json", "{}")
	writeTree(t, project, "web/pnpm-workspace.yaml", "configDependencies:\n  x: 1.0.0\n")
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	req, err := shipped(t)["pnpm"].Dependencies("web/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fetch.Prepare(root, req, nil, t.TempDir(), fetch.Options{}); err == nil || !strings.Contains(err.Error(), "web/pnpm-workspace.yaml") {
		t.Errorf("error %v, want a refusal that names web/pnpm-workspace.yaml", err)
	}
}

func writeTree(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAPnpmFetchRefusesEverySettingThatRunsCode: the settings by which a project's
// files have pnpm run a hooks file or fetch a package for its config.
func TestAPnpmFetchRefusesEverySettingThatRunsCode(t *testing.T) {
	for _, setting := range []string{"pnpmfile", "globalPnpmfile", "configDependencies"} {
		for name, body := range map[string]string{
			"pnpm-workspace.yaml": setting + ": x\n",
			"package.json":        `{"pnpm": {"` + setting + `": "x"}}`,
		} {
			t.Run(setting+" in "+name, func(t *testing.T) {
				project := t.TempDir()
				writeTree(t, project, "package.json", "{}")
				writeTree(t, project, name, body)
				root, err := os.OpenRoot(project)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				req, err := shipped(t)["pnpm"].Dependencies(".", nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fetch.Prepare(root, req, nil, t.TempDir(), fetch.Options{}); err == nil || !strings.Contains(err.Error(), "which this fetch refuses") {
					t.Errorf("error %v, want a refusal", err)
				}
			})
		}
	}
}

// TestAPnpmFetchRunsNoOtherPnpm runs a fetch's own commands with the pnpm that is
// there, in a project that names another and asks for it: nothing is asked of the
// registry. The project's setting overrides a variable, so only the flag stops it.
func TestAPnpmFetchRunsNoOtherPnpm(t *testing.T) {
	pnpm, err := exec.LookPath("pnpm")
	if err != nil {
		t.Skip("no pnpm")
	}
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer srv.Close()
	req, err := shipped(t)["pnpm"].Dependencies(".", nil)
	if err != nil {
		t.Fatal(err)
	}
	home, staging, dir := t.TempDir(), t.TempDir(), t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "PNPM_HOME=" + home + "/pnpm", "npm_config_registry=" + srv.URL, "npm_config_fetch_retries=0", "CI=1"}
	for _, x := range []string{"DATA", "CACHE", "STATE", "CONFIG"} {
		env = append(env, "XDG_"+x+"_HOME="+home+"/"+x)
	}
	for k, v := range req.Env {
		env = append(env, k+"="+strings.ReplaceAll(v, "{staging}", staging))
	}
	run := func(dir string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, pnpm, args...)
		cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, time.Second
		return cmd.CombinedOutput()
	}
	if out, err := run(t.TempDir(), "--version"); err != nil {
		t.Skipf("pnpm does not run here: %v: %s", err, out)
	}
	writeTree(t, dir, "package.json", `{"name": "p", "packageManager": "pnpm@9.0.0"}`)
	writeTree(t, dir, "pnpm-workspace.yaml", "packages: []\nmanagePackageManagerVersions: true\npmOnFail: download\n")
	for _, cmd := range req.Commands {
		if out, err := run(dir, cmd[1:]...); err != nil {
			t.Errorf("%v: %v: %s", cmd, err, out)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) > 0 {
		t.Errorf("the registry was asked for %q", asked)
	}
}
