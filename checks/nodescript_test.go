package checks

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The scripts are those of real projects, and then what must be refused.
func TestReadScript(t *testing.T) {
	tests := []struct {
		script  string
		runner  string
		args    []string
		paths   []string
		configs []string
		env     map[string]string
		why     string // of a script that is not understood
	}{
		{script: "vitest run", runner: "vitest"},
		{script: "vitest --run", runner: "vitest"},
		{script: "vitest", runner: "vitest"},
		{script: "vitest watch", runner: "vitest"},
		{script: "vitest --run --typecheck", runner: "vitest", args: []string{"--typecheck"}},
		{script: "vitest run --passWithNoTests", runner: "vitest", args: []string{"--passWithNoTests"}},
		{script: "vitest run --config vitest.test.config.ts", runner: "vitest", args: []string{"--config", "vitest.test.config.ts"}, configs: []string{"vitest.test.config.ts"}},
		{script: "vitest run -c=cfg/v.ts", runner: "vitest", args: []string{"-c=cfg/v.ts"}, configs: []string{"cfg/v.ts"}},
		{script: "jest", runner: "jest"},
		{script: "npx jest --runInBand", runner: "jest", args: []string{"--runInBand"}},
		{script: "jest --config='jest.e2e.json' src", runner: "jest", args: []string{"--config=jest.e2e.json", "src"}, paths: []string{"src"}, configs: []string{"jest.e2e.json"}},
		{script: "NODE_OPTIONS=--experimental-vm-modules jest --coverage", runner: "jest", env: map[string]string{"NODE_OPTIONS": "--experimental-vm-modules"}},
		{script: `TZ="Europe/London" CI=true vitest run --reporter verbose --outputFile out.xml --silent`, runner: "vitest", env: map[string]string{"TZ": "Europe/London", "CI": "true"}},
		{script: "vitest run --reporter=junit --outputFile.junit=x", why: "--outputFile.junit=x"},
		{script: "vitest run --coverage --coverage.reporter lcov --coverage.all --color src", runner: "vitest", args: []string{"src"}, paths: []string{"src"}},
		{script: "vitest run --coverage=false --silent true", runner: "vitest"},
		{script: "node --test", runner: "node", args: []string{"--test"}},
		{script: "node --test src/*.test.js", runner: "node", args: []string{"--test", "src/*.test.js"}, paths: []string{"src/*.test.js"}},
		{script: "node --test scripts/*.test.mjs", runner: "node", args: []string{"--test", "scripts/*.test.mjs"}, paths: []string{"scripts/*.test.mjs"}},
		{script: "node --no-warnings=ExperimentalWarning --test test/*.test.ts", runner: "node", args: []string{"--no-warnings=ExperimentalWarning", "--test", "test/*.test.ts"}, paths: []string{"test/*.test.ts"}},
		{script: "node --test --test-reporter=dot --test-reporter-destination=stdout test/*.test.ts", runner: "node", args: []string{"--test", "test/*.test.ts"}, paths: []string{"test/*.test.ts"}},
		{script: "node --import tsx -r ./setup.cjs --test --test-concurrency 1 'test/**/*.ts'", runner: "node", args: []string{"--import", "tsx", "-r", "./setup.cjs", "--test", "--test-concurrency", "1", "test/**/*.ts"}, paths: []string{"test/**/*.ts"}},

		{script: "playwright test", why: "not vitest, jest or node --test"},
		{script: "pnpm -r test", why: "calls \"pnpm\""},
		{script: "cd server && npm test", why: "uses the shell"},
		{script: "npm run test:scripts && npm run test --workspaces --if-present", why: "uses the shell"},
		{script: "vitest run; true", why: "uses the shell"},
		{script: "vitest run | tee log", why: "uses the shell"},
		{script: "vitest run > log", why: "uses the shell"},
		{script: "vitest run $EXTRA", why: "uses the shell"},
		{script: `vitest run "$EXTRA"`, why: "shell would change"},
		{script: "vitest run `ls`", why: "uses the shell"},
		{script: "vitest run 'src", why: "does not close"},
		{script: "vitest run # all of them", why: "uses the shell"},
		{script: "tsc -b && vitest run", why: "uses the shell"},
		{script: "tsc", why: "calls \"tsc\""},
		{script: "vitest run src/*.test.ts", why: "without quotes"},
		{script: "jest src/?.js", why: "without quotes"},
		{script: "jest --config cfg/*.json", why: "without quotes"},
		{script: "vitest run 'src/*.test.ts'", runner: "vitest", args: []string{"src/*.test.ts"}, paths: []string{"src/*.test.ts"}},
		{script: `jest "a[1]" --config=c*.js --coverage.include src/*.ts`, runner: "jest", args: []string{"a[1]", "--config=c*.js"}, paths: []string{"a[1]"}, configs: []string{"c*.js"}},
		{script: "vitest related src/a.ts", why: "runs vitest \"related\""},
		{script: "vitest typecheck", why: "runs vitest \"typecheck\""},
		{script: "vitest run --shard=1/2", why: "not known"},
		{script: "vitest run -t name", why: "\"-t\", which is not known"},
		{script: "jest --watchman", why: "not known"},
		{script: "jest --config", why: "no value"},
		{script: "jest --reporters default jest-junit", why: "more than one word"},
		{script: "node test.js", why: "before --test"},
		{script: "node test.js --test", why: "before --test"},
		{script: "node --experimental-vm-modules node_modules/jest/bin/jest.js", why: "before --test"},
		{script: "node --no-warnings", why: "without --test"},
		{script: "node --test --test-isolation=none", why: "not known"},
		{script: "node --test --experimental-test-coverage", why: "not known"},
		{script: "NODE_OPTIONS=--test-isolation=none node --test", why: "NODE_OPTIONS"},
		{script: "cross-env CI=1 TZ=UTC jest", runner: "jest", env: map[string]string{"CI": "1", "TZ": "UTC"}},
		{script: "A=1 cross-env NODE_OPTIONS='--experimental-vm-modules --no-warnings' npx jest", runner: "jest", env: map[string]string{"A": "1", "NODE_OPTIONS": "--experimental-vm-modules --no-warnings"}},
		{script: "npx cross-env CI=1 vitest run", runner: "vitest", env: map[string]string{"CI": "1"}},
		{script: "cross-env NODE_OPTIONS=--test-isolation=none node --test", why: "NODE_OPTIONS"},
		{script: "cross-env-shell CI=1 jest", why: "calls \"cross-env-shell\""},
		{script: "cross-env CI=1", why: "calls no runner"},
		{script: "jest --ci --watch --watchAll --colors --logHeapUsage -u", runner: "jest", args: []string{"--ci"}},
		{script: "jest --no-coverage --coverage=false src", runner: "jest", args: []string{"src"}, paths: []string{"src"}},
		{script: "jest --watch=false --watchAll=false --updateSnapshot --bail=2 src", runner: "jest", args: []string{"src"}, paths: []string{"src"}},
		{script: "jest --bail 1 -b --bail -b 3 src", runner: "jest", args: []string{"src"}, paths: []string{"src"}},
		{script: "jest --forceExit --detectOpenHandles --no-cache", runner: "jest", args: []string{"--forceExit", "--detectOpenHandles", "--no-cache"}},
		{script: "vitest --watch=false --no-watch --no-coverage --bail=1 --hideSkippedTests -u --update", runner: "vitest"},
		{script: "vitest --watch false --bail 1 src", runner: "vitest", args: []string{"src"}, paths: []string{"src"}},
		{script: "vitest run --no-file-parallelism --fileParallelism=false", runner: "vitest", args: []string{"--no-file-parallelism", "--fileParallelism=false"}},
		{script: "vitest run --ci", why: "not known"},
		{script: "vitest --watch", why: "not known"},
		{script: "vitest run --forceExit", why: "not known"},
		{script: "jest --no-file-parallelism", why: "not known"},
		{script: "node --test --forceExit", why: "not known"},
		{script: "node --test -u", why: "not known"},
		{script: "CI=1", why: "calls no runner"},
		{script: strings.Repeat("a", maxScriptBytes+1), why: "too long"},
	}
	for _, tt := range tests {
		got, err := readScript(tt.script)
		if tt.why != "" {
			if err == nil || !strings.Contains(err.Error(), tt.why) {
				t.Errorf("%q: %v, want a reason with %q", tt.script, err, tt.why)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tt.script, err)
			continue
		}
		if got.runner != tt.runner || !slices.Equal(got.args, tt.args) || !slices.Equal(got.paths, tt.paths) ||
			!slices.Equal(got.configs, tt.configs) || !maps.Equal(got.env, tt.env) {
			t.Errorf("%q = %+v", tt.script, got)
		}
	}
}

func TestCallsMembers(t *testing.T) {
	for script, want := range map[string]bool{
		"npm run test --workspaces --if-present": true,
		"npm test -w a -w b":                     true,
		"npm run test --workspace=back-end":      true,
		"CI=1 npm test --workspaces":             true,
		"pnpm -r test":                           true,
		"pnpm --recursive run test":              true,
		"pnpm --filter './packages/*' test":      true,
		"pnpm --filter=a test":                   true,
		"npm test":                               false,
		"npm run test:all":                       false,
		"pnpm -w test":                           false, // the workspace's root
		"npm run x -- --workspaces":              false,
		"yarn workspaces run test":               false,
		"turbo run test -r":                      false,
		"npm run a && npm test --workspaces":     false,
		"pnpm -r test; true":                     false,
		"pnpm -r test | cat":                     false,
		"":                                       false,
	} {
		if got := callsMembers(script); got != want {
			t.Errorf("callsMembers(%q) = %v", script, got)
		}
	}
}

func TestSupportedRunner(t *testing.T) {
	for _, tt := range []struct {
		runner, version string
		ok              bool
	}{
		{"vitest", "1.6.1", false}, {"vitest", "0.34.0(x@1)", false}, {"vitest", "2.0.0", true}, {"vitest", "9.1.0(vite@8)", true},
		{"jest", "28.1.3", false}, {"jest", "29.7.0", true}, {"jest", "31.0.0-alpha.1", true},
		{"jest", "", true}, {"vitest", "link:../vitest", true},
	} {
		if err := supported(tt.runner, tt.version); (err == nil) != tt.ok || err != nil && !strings.Contains(err.Error(), "older than") {
			t.Errorf("supported(%s, %s) = %v", tt.runner, tt.version, err)
		}
	}
}
