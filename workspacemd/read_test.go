package workspacemd

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentecosystem/project"
)

const secret = "S3CRET"

const designExample = "---\n" +
	"checks:\n" +
	"  lint:\n" +
	"    description: static analysis\n" +
	"    run: [\"golangci-lint\", \"run\", \"./...\"]\n" +
	"    timeout: 5m\n" +
	"  integration:\n" +
	"    build: [\"go\", \"test\", \"-c\", \"-o\", \"{out}/it.test\", \"./integration\"]\n" +
	"    run: [\"{out}/it.test\"]\n" +
	"    reader: exit\n" +
	"    restore: [\"integration/**/*_test.go\", \"integration/testdata/**\"]\n" +
	"    services: [db]\n" +
	"    env: {DATABASE_URL: \"postgres://postgres:example@db:5432/app\"}\n" +
	"services:\n" +
	"  file: compose.yaml\n" +
	"---\n" +
	"Run `lint` before `integration`; the integration tests need the `db`\n" +
	"service and take a minute.\n"

func TestTheDesignExample(t *testing.T) {
	// The design's restore patterns are not all in the grammar
	// (integration/**/*_test.go has a glob in the middle), so the example
	// is read with the second pattern alone as well as refused whole.
	_, _, err := Read("workspace.md", []byte(designExample))
	if err == nil || !strings.Contains(err.Error(), "checks.integration.restore") {
		t.Fatalf("want a restore refusal, got %v", err)
	}
	data := strings.Replace(designExample, `"integration/**/*_test.go", `, `"**/*_test.go", `, 1)
	f, notes, err := Read("workspace.md", []byte(data))
	if err != nil || len(notes) != 0 {
		t.Fatalf("err=%v notes=%v", err, notes)
	}
	sum := sha256.Sum256([]byte(data))
	want := project.File{
		Path: "workspace.md",
		Hash: hex.EncodeToString(sum[:]),
		Checks: []project.Check{
			{Name: "lint", Description: "static analysis", Run: [][]string{{"golangci-lint", "run", "./..."}}, TimeoutSeconds: 300},
			{
				Name:     "integration",
				Build:    [][]string{{"go", "test", "-c", "-o", "{out}/it.test", "./integration"}},
				Run:      [][]string{{"{out}/it.test"}},
				Reader:   "exit",
				Restore:  []string{"**/*_test.go", "integration/testdata/**"},
				Services: []string{"db"},
				Env:      map[string]string{"DATABASE_URL": "postgres://postgres:example@db:5432/app"},
			},
		},
		ServicesFile: "compose.yaml",
		Body:         "Run `lint` before `integration`; the integration tests need the `db`\nservice and take a minute.",
	}
	if !reflect.DeepEqual(f, want) {
		t.Fatalf("got  %+v\nwant %+v", f, want)
	}
}

func fm(front string) []byte { return []byte("---\n" + front + "\n---\nbody\n") }

func TestReads(t *testing.T) {
	tests := []struct {
		name string
		data string
		want func(t *testing.T, f project.File)
	}{
		{"no front matter", "Just text.\n\nMore.\n", func(t *testing.T, f project.File) {
			if f.Body != "Just text.\n\nMore." || len(f.Checks) != 0 {
				t.Fatalf("%+v", f)
			}
		}},
		{"empty file", "", func(t *testing.T, f project.File) {
			if f.Body != "" || f.Hash == "" {
				t.Fatalf("%+v", f)
			}
		}},
		{"empty front matter", "---\n---\nbody", func(t *testing.T, f project.File) {
			if f.Body != "body" {
				t.Fatalf("%+v", f)
			}
		}},
		{"comments only", "---\n# nothing\n---\n", func(t *testing.T, f project.File) {}},
		{"CRLF", "---\r\nchecks:\r\n  a:\r\n    run: [x]\r\n---\r\nline one\r\nline two\r\n", func(t *testing.T, f project.File) {
			if len(f.Checks) != 1 || f.Body != "line one\nline two" {
				t.Fatalf("%+v", f)
			}
		}},
		{"commands: one", string(fm("checks:\n  a:\n    run: [go, test]")), func(t *testing.T, f project.File) {
			if !reflect.DeepEqual(f.Checks[0].Run, [][]string{{"go", "test"}}) {
				t.Fatalf("%+v", f.Checks[0].Run)
			}
		}},
		{"commands: several", string(fm("checks:\n  a:\n    run: [[go, vet], [go, test]]")), func(t *testing.T, f project.File) {
			if !reflect.DeepEqual(f.Checks[0].Run, [][]string{{"go", "vet"}, {"go", "test"}}) {
				t.Fatalf("%+v", f.Checks[0].Run)
			}
		}},
		{"dollar passes through", string(fm("checks:\n  a:\n    run: [sh, -c, \"echo $HOME $$ ${X}\"]")), func(t *testing.T, f project.File) {
			if f.Checks[0].Run[0][2] != "echo $HOME $$ ${X}" {
				t.Fatalf("%q", f.Checks[0].Run[0][2])
			}
		}},
		{"timeouts", string(fm("checks:\n  a:\n    run: [x]\n    timeout: 90s\n  b:\n    run: [x]\n    timeout: 120\n  c:\n    run: [x]\n    timeout: 1h")), func(t *testing.T, f project.File) {
			// c is over the 1800 cap and dropped.
			if len(f.Checks) != 2 || f.Checks[0].TimeoutSeconds != 90 || f.Checks[1].TimeoutSeconds != 120 {
				t.Fatalf("%+v", f.Checks)
			}
		}},
		{"env scalars", string(fm("checks:\n  a:\n    run: [x]\n    env: {N: 5, B: true, S: hi}")), func(t *testing.T, f project.File) {
			if !reflect.DeepEqual(f.Checks[0].Env, map[string]string{"N": "5", "B": "true", "S": "hi"}) {
				t.Fatalf("%+v", f.Checks[0].Env)
			}
		}},
		{"language servers", string(fm("language_servers:\n  go:\n    command: [gopls, serve]")), func(t *testing.T, f project.File) {
			if !reflect.DeepEqual(f.LanguageServers, []project.LanguageServer{{Ecosystem: "go", Command: []string{"gopls", "serve"}}}) {
				t.Fatalf("%+v", f.LanguageServers)
			}
		}},
		{"a fence-like line in the body", "---\nchecks: {}\n---\na\n---\nb\n", func(t *testing.T, f project.File) {
			if f.Body != "a\n---\nb" {
				t.Fatalf("%q", f.Body)
			}
		}},
		{"three dashes with trailing text is not a fence", "---x\nbody", func(t *testing.T, f project.File) {
			if f.Body != "---x\nbody" {
				t.Fatalf("%q", f.Body)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _, err := Read("workspace.md", []byte(tt.data))
			if err != nil {
				t.Fatal(err)
			}
			tt.want(t, f)
		})
	}
}

func TestRefusals(t *testing.T) {
	check := func(body string) string { return "checks:\n  a:\n    run: [x]\n" + body }
	tests := []struct {
		name  string
		front string
		want  string
	}{
		{"unknown top key", "bogus: 1", "workspace.md: bogus: line 2: not a key this reader knows"},
		{"unknown check key", check("    wat: 1"), "checks.a.wat: line 5: not a key this reader knows"},
		{"image", check("    image: " + secret), "checks.a.image: line 5: not something a project file may set"},
		{"network", check("    network: " + secret), "not something a project file may set"},
		{"hosts", check("    hosts: [" + secret + "]"), "not something a project file may set"},
		{"fetch", check("    fetch: " + secret), "not something a project file may set"},
		{"cache", check("    cache: " + secret), "not something a project file may set"},
		{"caches", check("    caches: " + secret), "not something a project file may set"},
		{"secrets", check("    secrets: [" + secret + "]"), "not something a project file may set"},
		{"limits", check("    limits: {" + secret + ": 1}"), "not something a project file may set"},
		{"memory", check("    memory: " + secret), "not something a project file may set"},
		{"cpus", check("    cpus: 2"), "not something a project file may set"},
		{"privileged", check("    privileged: true"), "not something a project file may set"},
		{"volumes", check("    volumes: [" + secret + "]"), "not something a project file may set"},
		{"ports", check("    ports: [80]"), "not something a project file may set"},
		{"baseline", check("    baseline: " + secret), "checks.a.baseline: line 5: not built yet"},
		{"carry", check("    carry: " + secret), "not built yet"},
		{"top image", "image: " + secret, "image: line 2: not something a project file may set"},
		{"services other key", "services:\n  file: c.yaml\n  image: " + secret, "services.image: line 4: not something"},
		{"language other key", "language_servers:\n  go:\n    command: [x]\n    env: " + secret, "language_servers.go.env: line 5: not a key this reader knows"},
		{"string command", "checks:\n  a:\n    run: go test " + secret, "write the command as a list of arguments"},
		{"mixed commands", "checks:\n  a:\n    run: [[x], y]", "mixes arguments"},
		{"number argument", "checks:\n  a:\n    run: [x, 5]", "an entry is not a string"},
		{"check not a mapping", "checks:\n  a: " + secret, "checks.a: line 3: must be a mapping"},
		{"checks list", "checks: [" + secret + "]", "checks: line 2: must be a mapping"},
		{"env nested", check("    env: {A: [" + secret + "]}"), "must be a string, number or boolean"},
		{"env null", check("    env: {A: }"), "must be a string, number or boolean"},
		{"timeout garbage", check("    timeout: soon" + secret), "not a duration"},
		{"timeout fraction", check("    timeout: 1500ms"), "whole number of seconds"},
		{"timeout negative", check("    timeout: -5"), "must not be negative"},
		{"timeout list", check("    timeout: [1]"), "must be a duration"},
		{"description number", check("    description: 5"), "must be a string"},
		{"restore not list", check("    restore: " + secret), "must be a list of strings"},
		{"not a mapping", "[" + secret + "]", "front matter: line 2: must be a mapping"},
		{"bad grammar value", check("    restore: [\"a/*/b" + secret + "\"]"), "checks.a.restore"},
		{"reserved env", check("    env: {DOCKER_HOST: " + secret + "}"), "checks.a.env.DOCKER_HOST"},
		{"anchor", "x: &a 1", "an anchor is not read"},
		{"alias", "x: &a 1\ny: *a", "an alias is not read"},
		{"merge key", "base: &b {x: 1}\nchecks:\n  <<: *b", "a merge key (<<) is not read"},
		{"custom tag", "x: !custom " + secret, "a tag is not read"},
		{"non-string key", "1: x", "a mapping key that is not a string"},
		{"repeated key", "checks: {}\nchecks: {}", "a key is repeated (line 3)"},
		{"deep", strings.Repeat("a:\n", 0) + deepYAML(20), "nesting deeper than 16"},
		{"invalid yaml", "checks: [" + secret, "the front matter is not valid YAML"},
		{"two documents", "checks: {}\n--- \nchecks: {}", "more than one document"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Read("workspace.md", fm(tt.front))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to hold %q", err, tt.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error quotes the file: %v", err)
			}
		})
	}
}

func deepYAML(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(strings.Repeat("  ", i) + "k:\n")
	}
	return b.String() + strings.Repeat("  ", n) + "v: 1"
}

func TestUnterminatedFence(t *testing.T) {
	_, _, err := Read("workspace.md", []byte("---\nchecks: {}\nbody never closes\n"))
	if err == nil || !strings.Contains(err.Error(), "never closed") {
		t.Fatalf("err = %v", err)
	}
}

func TestSizeBoundBeforeParsing(t *testing.T) {
	_, _, err := Read("workspace.md", []byte("---\n"+strings.Repeat("a", MaxInputBytes)))
	if err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("err = %v", err)
	}
}

func TestEveryProblemInOneError(t *testing.T) {
	_, _, err := Read("web/workspace.md", fm("bogus: 1\nchecks:\n  a:\n    run: x\n    image: y"))
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{"web/workspace.md: bogus", "checks.a.run", "checks.a.image"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in %v", w, err)
		}
	}
}

func TestValidationNotesAndErrorsComeBack(t *testing.T) {
	f, notes, err := Read("web/workspace.md", fm("services:\n  file: c.yaml\nchecks:\n  a:\n    run: [x]"))
	if err != nil || f.ServicesFile != "" || len(notes) != 1 {
		t.Fatalf("f=%+v notes=%v err=%v", f, notes, err)
	}
	_, _, err = Read("workspace.md", fm("checks:\n  Bad:\n    run: [x]"))
	if err == nil || !strings.Contains(err.Error(), "not a check name") {
		t.Fatalf("err=%v", err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add([]byte(designExample))
	f.Add([]byte("---\nchecks:\n  a:\n    run: [x]\n---\n"))
	f.Add([]byte("---\r\nx: &a 1\r\ny: *a\r\n---\r\n"))
	f.Add([]byte("---\nchecks: {a: {run: [[x]], timeout: 1h, env: {A: b}}}\n---\n"))
	f.Add([]byte("---\n"))
	f.Add([]byte("no front matter"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, notes, err := Read("workspace.md", data)
		if err != nil && file.Path != "" {
			t.Fatalf("a refused file came back with data: %+v", file)
		}
		_ = notes
	})
}
