package agentecosystem_test

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace/ecosystem"

	"github.com/ChristopherDavenport/agentecosystem"
)

// What agentworkspace v0.0.31 set for every cache's command, and the host's
// variables it passed to every one beside the cache's Env. Each shipped command
// now has only what its tool needs, and these are what it is compared against.
var (
	setForCommands = map[string]string{
		"GOTOOLCHAIN": "local", "GOWORK": "off", "GOFLAGS": "", "COREPACK_ENABLE_PROJECT_SPEC": "0",
		"COREPACK_ENABLE_NETWORK": "0", "COREPACK_ENABLE_DOWNLOAD_PROMPT": "0", "npm_config_offline": "true",
	}
	passedToCommands = []string{
		"XDG_CACHE_HOME", "XDG_DATA_HOME", "GOPATH", "GOMODCACHE", "CARGO_HOME",
		"UV_CACHE_DIR", "npm_config_cache", "PNPM_HOME",
	}
)

// TestShippedCacheCommandsSee holds each shipped cache's command to its whole
// environment: what it sets, HOME, PATH, and of a host that sets everything, the
// variables it passes, the cache's Env and the XDG homes among them.
func TestShippedCacheCommandsSee(t *testing.T) {
	goSet := []string{"GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS="}
	nodeSet := []string{
		"COREPACK_ENABLE_PROJECT_SPEC=0", "COREPACK_ENABLE_NETWORK=0",
		"COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "npm_config_offline=true",
	}
	want := map[string]struct{ set, passed []string }{
		"go mod":         {goSet, []string{"GOPATH", "GOMODCACHE"}},
		"go build":       {goSet, []string{"GOCACHE"}},
		"npm cache":      {nodeSet, []string{"npm_config_cache"}},
		"pnpm store":     {nodeSet, []string{"PNPM_HOME", "npm_config_store_dir"}},
		"pnpm metadata":  {nodeSet, []string{"npm_config_cache_dir"}},
		"cargo registry": {nil, []string{"CARGO_HOME"}},
		"cargo git":      {nil, []string{"CARGO_HOME"}},
		"uv cache":       {nil, []string{"UV_CACHE_DIR"}},
		"uv python":      {nil, []string{"UV_PYTHON_INSTALL_DIR"}},
	}

	environ := []string{"UNLISTED=x", "HOME=/host/home", "PATH=/host/bin"}
	for k := range setForCommands {
		environ = append(environ, k+"=host")
	}
	for _, k := range append(slices.Clone(passedToCommands), "GOCACHE", "npm_config_store_dir", "npm_config_cache_dir", "UV_PYTHON_INSTALL_DIR") {
		environ = append(environ, k+"=/host/"+k)
	}
	cache := t.TempDir()
	seen := 0
	for name, e := range shipped(t) {
		for _, c := range e.Caches() {
			if c.Dir.Command == nil {
				continue
			}
			key := name + " " + c.Name
			w, ok := want[key]
			if !ok {
				t.Errorf("%s: no row says what its command sees", key)
				continue
			}
			seen++
			env := append(slices.Clone(w.set), "HOME=/home/maker", "PATH=/usr/bin")
			for _, k := range append([]string{"XDG_CACHE_HOME", "XDG_DATA_HOME"}, w.passed...) {
				env = append(env, k+"=/host/"+k)
			}
			var got []string
			_, err := ecosystem.ResolveCacheDir(context.Background(), c, ecosystem.ResolveOptions{
				Home: "/home/maker", Path: "/usr/bin", Environ: environ,
				Run: func(_ context.Context, _ string, env, _ []string) ([]byte, error) {
					got = env
					return []byte(cache + "\n"), nil
				},
			})
			if err != nil {
				t.Errorf("%s: %v", key, err)
				continue
			}
			slices.Sort(got)
			slices.Sort(env)
			if !slices.Equal(got, env) {
				t.Errorf("%s: the command sees\n %v\nwant\n %v", key, got, env)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("%d cache commands, want %d", seen, len(want))
	}
}

// TestShippedCacheCommandsPrintWhatTheyDid runs each shipped cache's command on
// this host, with its own environment and with the old full one, and compares
// the directories: once over the host's environment as it is, and once with the
// tools' homes moved. A command whose tool is missing is skipped:
// CI has Go alone, so npm's, pnpm's and uv's are shown where they are installed.
func TestShippedCacheCommandsPrintWhatTheyDid(t *testing.T) {
	skipWithoutShell(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	// Cargo's commands are sh alone, and run no cargo.
	tools := map[string]string{"go": "go", "npm": "npm", "pnpm": "pnpm", "cargo": "sh", "uv": "uv"}
	for name, e := range shipped(t) {
		for _, c := range e.Caches() {
			if c.Dir.Command == nil {
				continue
			}
			for _, moved := range []bool{false, true} {
				label := "as is"
				if moved {
					label = "moved"
				}
				t.Run(name+"/"+c.Name+"/"+label, func(t *testing.T) {
					if _, err := exec.LookPath(tools[name]); err != nil {
						t.Skip(err)
					}
					environ := os.Environ()
					if moved {
						for _, k := range []string{"GOPATH", "CARGO_HOME", "UV_CACHE_DIR", "npm_config_cache", "PNPM_HOME"} {
							environ = append(environ, k+"="+t.TempDir())
						}
					}
					opts := ecosystem.ResolveOptions{Home: home, Path: os.Getenv("PATH"), Environ: environ, Timeout: time.Minute}
					full := c
					full.DirEnv, full.DirPass = setForCommands, passedToCommands
					want, err := ecosystem.ResolveCacheDir(context.Background(), full, opts)
					if err != nil {
						t.Skipf("the command does not run here with the full environment either: %v", err)
					}
					got, err := ecosystem.ResolveCacheDir(context.Background(), c, opts)
					if err != nil {
						t.Fatalf("error = %v; with the full environment it printed %s", err, want.Path)
					}
					if got.Path != want.Path {
						t.Errorf("got %s, want %s", got.Path, want.Path)
					}
					t.Log(got.Path)
				})
			}
		}
	}
}

// TestShippedDirsJoinToTheOldLists: a maker of every shipped language skips what
// agentworkspace v0.0.31's fetch skipped by default. .git, which was in the old
// list, fetch never enters whatever it is told.
func TestShippedDirsJoinToTheOldLists(t *testing.T) {
	var never, onlyTracked []string
	for _, e := range shipped(t) {
		d := e.Dirs()
		never = append(never, d.Never...)
		onlyTracked = append(onlyTracked, d.OnlyTracked...)
	}
	for what, l := range map[string]struct{ got, want []string }{
		"never": {never, []string{"node_modules"}},
		"only tracked": {onlyTracked, []string{
			"target", ".venv", "venv", "__pycache__", ".tox", ".pnpm-store", "vendor",
			"dist", "build", ".next", ".cache",
		}},
	} {
		slices.Sort(l.got)
		slices.Sort(l.want)
		if got := slices.Compact(l.got); !slices.Equal(got, l.want) {
			t.Errorf("%s = %v, want %v", what, got, l.want)
		}
	}
}

// TestCacheCommandVariablesAndDirs holds a config's dir_env, dir_pass and dirs to
// what FromConfig allows.
func TestCacheCommandVariablesAndDirs(t *testing.T) {
	command := func(c *agentecosystem.Config) {
		c.Caches[0].Dir = ecosystem.CacheDir{Command: []string{"tool", "dir"}}
	}
	env := func(k, v string) func(*agentecosystem.Config) {
		return func(c *agentecosystem.Config) {
			command(c)
			c.Caches[0].DirEnv = map[string]string{k: v}
		}
	}
	pass := func(k string) func(*agentecosystem.Config) {
		return func(c *agentecosystem.Config) {
			command(c)
			c.Caches[0].DirPass = []string{k}
		}
	}
	tests := []struct {
		name    string
		edit    func(*agentecosystem.Config)
		wantErr bool
	}{
		{"dir_env", env("TOOL_OFFLINE", "1"), false},
		{"dir_env empty value", env("TOOL_FLAGS", ""), false},
		{"dir_pass", pass("TOOL_ROOT"), false},
		{"dir_env on a path", func(c *agentecosystem.Config) { c.Caches[0].DirEnv = map[string]string{"A": "1"} }, true},
		{"dir_pass on a path", func(c *agentecosystem.Config) { c.Caches[0].DirPass = []string{"A"} }, true},
		{"dir_env bad name", env("A=B", "1"), true},
		{"dir_env HOME", env("HOME", "/x"), true},
		{"dir_env PATH", env("PATH", "/x"), true},
		{"dir_env credential", env("TOOL_TOKEN", "x"), true},
		{"dir_env NUL", env("A", "x\x00"), true},
		{"dir_env place's home", env("A", "{home}/x"), true},
		{"dir_env URL with user", env("A", "https://u:p@example.com/"), true},
		{"dir_pass empty", pass(""), true},
		{"dir_pass HOME", pass("HOME"), true},
		{"dir_pass PATH", pass("PATH"), true},
		{"dir_pass credential", pass("NPM_KEY"), true},
		{"dirs", func(c *agentecosystem.Config) { c.Dirs.Never = []string{".tool"} }, false},
		{"dirs never a path", func(c *agentecosystem.Config) { c.Dirs.Never = []string{"a/b"} }, true},
		{"dirs never ..", func(c *agentecosystem.Config) { c.Dirs.Never = []string{".."} }, true},
		{"dirs only tracked .", func(c *agentecosystem.Config) { c.Dirs.OnlyTracked = []string{"."} }, true},
		{"dirs only tracked empty", func(c *agentecosystem.Config) { c.Dirs.OnlyTracked = []string{""} }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			tt.edit(&c)
			if _, err := agentecosystem.FromConfig("tool", c); (err != nil) != tt.wantErr {
				t.Errorf("FromConfig error = %v, want error %v", err, tt.wantErr)
			}
		})
	}
}

// TestDirsAndCacheVariablesAreCopies: a change to what Dirs and Caches return
// does not reach the next call.
func TestDirsAndCacheVariablesAreCopies(t *testing.T) {
	c := base()
	c.Caches[0].Dir = ecosystem.CacheDir{Command: []string{"tool", "dir"}}
	c.Caches[0].DirEnv = map[string]string{"A": "1"}
	c.Caches[0].DirPass = []string{"B"}
	c.Dirs = ecosystem.Dirs{Never: []string{"n"}, OnlyTracked: []string{"o"}}
	e, err := agentecosystem.FromConfig("tool", c)
	if err != nil {
		t.Fatal(err)
	}
	e.Caches()[0].DirEnv["A"] = "2"
	e.Caches()[0].DirPass[0] = "C"
	e.Dirs().Never[0] = "x"
	e.Dirs().OnlyTracked[0] = "x"
	if got := e.Caches()[0]; got.DirEnv["A"] != "1" || got.DirPass[0] != "B" {
		t.Errorf("Caches changed through a returned value: %v %v", got.DirEnv, got.DirPass)
	}
	if got, want := e.Dirs(), (ecosystem.Dirs{Never: []string{"n"}, OnlyTracked: []string{"o"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("Dirs = %+v, want %+v", got, want)
	}
}
