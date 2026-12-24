package checks

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestReadPnpmLock(t *testing.T) {
	const v9 = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true

importers:

  .:
    devDependencies:
      vitest:
        specifier: ^3.0.0
        version: 3.2.4

  packages/client: {}

  'packages/has space':
    dependencies:
      '@scope/dep':
        specifier: workspace:*
        version: link:../x
      jest:
        specifier: ^30
        version: 30.0.0
    dependenciesMeta:
      '@scope/dep':
        injected: true

packages:

  '@x/y@1.0.0':
    resolution: {integrity: sha512-x}
`
	tests := []struct {
		name, lock string
		members    []string
		runners    map[string]string // directory -> runners
		fails      bool
	}{
		{name: "v9", lock: v9, members: []string{"packages/client", "packages/has space"}, runners: map[string]string{"": "vitest", "packages/has space": "jest"}},
		{name: "a document of pnpm's own first", lock: "---\nlockfileVersion: '9.0'\nimporters:\n  .:\n    packageManagerDependencies:\n      pnpm:\n        specifier: 10\n\n---\n" + v9,
			members: []string{"packages/client", "packages/has space"}, runners: map[string]string{"": "vitest", "packages/has space": "jest"}},
		{name: "v6 single package", lock: "lockfileVersion: '6.0'\n\ndevDependencies:\n  vitest:\n    specifier: 1\n    version: 1.0.0\n\npackages:\n\n  /x@1:\n    dev: true\n", runners: map[string]string{"": "vitest"}},
		{name: "v5", lock: "lockfileVersion: 5.4\n\nspecifiers:\n  jest: 1\n\ndependencies:\n  jest: 1.0.0\n", runners: map[string]string{"": "jest"}},
		{name: "v5 with importers", lock: "lockfileVersion: 5.4\nimporters:\n  .:\n    specifiers:\n      a: 1\n", fails: true},
		{name: "another version with importers", lock: "lockfileVersion: '12.0'\nimporters:\n  .: {}\n", fails: true},
		{name: "a flow mapping", lock: "lockfileVersion: '9.0'\nimporters:\n  .: {dependencies: {}}\n", fails: true},
		{name: "an odd indent", lock: "lockfileVersion: '9.0'\nimporters:\n   a: {}\n", fails: true},
		{name: "a tab", lock: "lockfileVersion: '9.0'\nimporters:\n  \ta: {}\n", fails: true},
		{name: "an unknown section", lock: "lockfileVersion: '9.0'\nimporters:\n  .:\n    other:\n", fails: true},
		{name: "an anchor", lock: "lockfileVersion: '9.0'\nimporters:\n  &a x: {}\n", fails: true},
		{name: "a section with no importer", lock: "lockfileVersion: '9.0'\nimporters:\n    dependencies:\n", fails: true},
		{name: "a line that is no key", lock: "lockfileVersion: '9.0'\nnonsense\n", fails: true},
	}
	for _, tt := range tests {
		l, err := readPnpmLock([]byte(tt.lock))
		if tt.fails {
			if err == nil {
				t.Errorf("%s: read %+v", tt.name, l)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if !slices.Equal(l.members, tt.members) || !maps.Equal(installed(l), tt.runners) {
			t.Errorf("%s: %v %v", tt.name, l.members, installed(l))
		}
	}
}

func installed(l nodeLock) map[string]string {
	out := map[string]string{}
	for dir, rs := range l.runners {
		out[dir] = strings.Join(slices.Sorted(maps.Keys(rs)), ",")
	}
	return out
}

func TestReadNpmLock(t *testing.T) {
	tests := []struct {
		name, lock string
		members    []string
		runners    map[string]string
		fails      bool
	}{
		{
			name: "v3",
			lock: `{"lockfileVersion":3,"packages":{"":{"name":"x"},"packages/b":{},"packages/a":{"devDependencies":{}},
				"node_modules/vitest":{"version":"3.0.0"},"packages/a/node_modules/jest":{},
				"node_modules/a":{"link":true},"node_modules/x/node_modules/jest":{},"node_modules/vitest-x":{},"../out":{}}}`,
			members: []string{"../out", "packages/a", "packages/b"},
			runners: map[string]string{"": "vitest", "packages/a": "jest"},
		},
		{name: "v2 has both keys", lock: `{"lockfileVersion":2,"packages":{"":{}},"dependencies":{"jest":{}}}`, runners: map[string]string{}},
		{name: "v1", lock: `{"lockfileVersion":1,"dependencies":{"jest":{"version":"29.0.0"},"x":{}}}`, runners: map[string]string{"": "jest"}},
		{name: "not an object", lock: `[]`, fails: true},
		{name: "cut off", lock: `{"packages":{"a":`, fails: true},
	}
	for _, tt := range tests {
		l, err := readNpmLock([]byte(tt.lock))
		if tt.fails {
			if err == nil {
				t.Errorf("%s: read %+v", tt.name, l)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if !slices.Equal(l.members, tt.members) || !maps.Equal(installed(l), tt.runners) {
			t.Errorf("%s: %v %v", tt.name, l.members, installed(l))
		}
	}
}

func TestLockVersions(t *testing.T) {
	npm := func(src string) nodeLock {
		l, err := readNpmLock([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	pnpm := func(src string) nodeLock {
		l, err := readPnpmLock([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for name, tt := range map[string]struct {
		lock    nodeLock
		member  string
		version string
	}{
		"npm":                   {npm(`{"packages":{"node_modules/vitest":{"version":"3.2.4","engines":{"node":"18"}}}}`), "", "3.2.4"},
		"npm, the member's own": {npm(`{"packages":{"node_modules/vitest":{"version":"3.0.0"},"a":{},"a/node_modules/vitest":{"version":"1.0.0"}}}`), "a", "1.0.0"},
		"npm 1":                 {npm(`{"lockfileVersion":1,"dependencies":{"vitest":{"version":"0.1.0"}}}`), "", "0.1.0"},
		"pnpm":                  {pnpm("lockfileVersion: '9.0'\nimporters:\n  .:\n    devDependencies:\n      vitest:\n        specifier: ^3\n        version: 3.2.4(vite@6)\n      x:\n        specifier: 1\n        version: 9.9.9\n"), "", "3.2.4(vite@6)"},
		"pnpm 6, no importers":  {pnpm("lockfileVersion: '6.0'\ndevDependencies:\n  vitest:\n    specifier: ^1\n    version: 1.2.0\n  x:\n    specifier: 1\n    version: 9.9.9\n"), "", "1.2.0"},
		"pnpm 5":                {pnpm("lockfileVersion: 5.4\ndependencies:\n  vitest: 0.34.0\n"), "", "0.34.0"},
	} {
		if _, version, ok := tt.lock.at(false, tt.member, "vitest"); !ok || version != tt.version {
			t.Errorf("%s: %q, %v; want %q", name, version, ok, tt.version)
		}
	}
}
