package project

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const secret = "S3CRET"

func okCheck(name string) Check {
	return Check{Name: name, Run: [][]string{{"go", "test", "./..."}}}
}

func TestValidateRules(t *testing.T) {
	tests := []struct {
		name string
		edit func(f *File)
		want string // substring of the error; "" is none
	}{
		{"ok", func(f *File) {}, ""},
		{"bad name", func(f *File) { f.Checks[0].Name = "Bad_" + secret }, "name is not a check name"},
		{"long name", func(f *File) { f.Checks[0].Name = "a" + strings.Repeat("b", 40) }, "name is not a check name"},
		{"duplicate", func(f *File) { f.Checks = append(f.Checks, okCheck("lint")) }, "name appears twice"},
		{"no run", func(f *File) { f.Checks[0].Run = nil }, "checks.lint.run: is required"},
		{"empty argv", func(f *File) { f.Checks[0].Run = [][]string{{}} }, "command 1 is empty"},
		{"empty program", func(f *File) { f.Checks[0].Run = [][]string{{""}} }, "command 1 is empty"},
		{"NUL", func(f *File) { f.Checks[0].Build = [][]string{{"a\x00" + secret}} }, "holds a NUL"},
		{"abs dir", func(f *File) { f.Checks[0].Dir = "/" + secret }, "checks.lint.dir"},
		{"dotdot dir", func(f *File) { f.Checks[0].Dir = "../" + secret }, "checks.lint.dir"},
		{"unclean dir", func(f *File) { f.Checks[0].Dir = "a//" + secret }, "checks.lint.dir"},
		{"env name", func(f *File) { f.Checks[0].Env = map[string]string{"1" + secret: "x"} }, "not a valid variable name"},
		{"env docker", func(f *File) { f.Checks[0].Env = map[string]string{"docker_host": secret} }, "checks.lint.env.docker_host"},
		{"env LD", func(f *File) { f.Checks[0].Env = map[string]string{"LD_PRELOAD": secret} }, "checks.lint.env.LD_PRELOAD"},
		{"env PATH", func(f *File) { f.Checks[0].Env = map[string]string{"PATH": secret} }, "checks.lint.env.PATH"},
		{"env ok", func(f *File) { f.Checks[0].Env = map[string]string{"DATABASE_URL": secret} }, ""},
		{"env NUL", func(f *File) { f.Checks[0].Env = map[string]string{"A": "x\x00" + secret} }, "value holds a NUL"},
		{"negative timeout", func(f *File) { f.Checks[0].TimeoutSeconds = -1 }, "must not be negative"},
		{"reader", func(f *File) { f.Checks[0].Reader = "nope" + secret }, "not the name of a reader"},
		{"reader ok", func(f *File) { f.Checks[0].Reader = "tap" }, ""},
		{"restore", func(f *File) { f.Checks[0].Restore = []string{"a/*/b" + secret} }, "restore grammar"},
		{"remove", func(f *File) { f.Checks[0].Remove = []string{"/abs" + secret} }, "checks.lint.remove"},
		{"restore ok", func(f *File) { f.Checks[0].Restore = []string{"**/*_test.go", "it/**"} }, ""},
		{"service name", func(f *File) { f.Checks[0].Services = []string{"DB" + secret} }, "not a service name"},
		{"service repeat", func(f *File) { f.Checks[0].Services = []string{"db", "db"} }, "repeats"},
		{"services file", func(f *File) { f.ServicesFile = "../" + secret }, "services.file"},
		{"services file abs", func(f *File) { f.ServicesFile = "/" + secret }, "services.file"},
		{"services file ok", func(f *File) { f.ServicesFile = "deploy/compose.yaml" }, ""},
		{"language empty eco", func(f *File) { f.LanguageServers = []LanguageServer{{Command: []string{"x"}}} }, "ecosystem is empty"},
		{"language no command", func(f *File) { f.LanguageServers = []LanguageServer{{Ecosystem: "go"}} }, "command"},
		{"language twice", func(f *File) {
			f.LanguageServers = []LanguageServer{{"go", []string{"gopls"}}, {"go", []string{"gopls"}}}
		}, "appears twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := File{Path: "workspace.md", Checks: []Check{okCheck("lint")}}
			tt.edit(&f)
			_, err := f.Validate(Options{})
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to hold %q", err, tt.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error quotes a value: %v", err)
			}
			if !strings.Contains(err.Error(), "workspace.md: ") {
				t.Fatalf("error does not name the file: %v", err)
			}
		})
	}
}

func TestValidateJoinsEveryProblem(t *testing.T) {
	f := File{Path: "workspace.md", Checks: []Check{{Name: "a", Dir: "/x"}, {Name: "b", Reader: "zzz", Run: [][]string{{"x"}}}}}
	_, err := f.Validate(Options{})
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{"checks.a.run", "checks.a.dir", "checks.b.reader"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in %v", w, err)
		}
	}
}

func TestTimeoutOverTheCapRefusesThatCheckAlone(t *testing.T) {
	slow := okCheck("slow")
	slow.TimeoutSeconds = 1801
	f := File{Path: "workspace.md", Checks: []Check{slow, okCheck("fast")}}
	notes, err := f.Validate(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Checks) != 1 || f.Checks[0].Name != "fast" {
		t.Fatalf("checks = %+v", f.Checks)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "checks.slow: timeout") {
		t.Fatalf("notes = %v", notes)
	}
	g := File{Path: "workspace.md", Checks: []Check{slow}}
	slow.TimeoutSeconds = 1800
	g.Checks = []Check{slow}
	if _, err := g.Validate(Options{}); err != nil || len(g.Checks) != 1 {
		t.Fatalf("at the cap: %v %v", err, g.Checks)
	}
}

func TestTooManyChecks(t *testing.T) {
	f := File{Path: "workspace.md"}
	for i := range 3 {
		f.Checks = append(f.Checks, okCheck("c"+string(rune('a'+i))))
	}
	if _, err := f.Validate(Options{MaxChecks: 2}); err == nil {
		t.Fatal("no error")
	}
}

func TestNestedFileMayNotNameServices(t *testing.T) {
	f := File{Path: "web/workspace.md", ServicesFile: "compose.yaml", Checks: []Check{okCheck("lint")}}
	notes, err := f.Validate(Options{})
	if err != nil || f.ServicesFile != "" || len(notes) != 1 || !strings.Contains(notes[0], "services.file") {
		t.Fatalf("err=%v file=%q notes=%v", err, f.ServicesFile, notes)
	}
}

func TestBodyIsCutAtALineEnd(t *testing.T) {
	f := File{Path: "workspace.md", Body: strings.Repeat("0123456789\n", 10)}
	notes, err := f.Validate(Options{MaxBodyBytes: 35})
	if err != nil || len(notes) != 1 {
		t.Fatalf("%v %v", err, notes)
	}
	if f.Body != "0123456789\n0123456789\n0123456789" {
		t.Fatalf("body = %q", f.Body)
	}
}

func TestDefinitive(t *testing.T) {
	c := okCheck("x")
	if c.Definitive() {
		t.Error("no restore is definitive")
	}
	c.Restore = []string{"**/*_test.go"}
	if !c.Definitive() {
		t.Error("restore is not definitive")
	}
}

func TestPlan(t *testing.T) {
	c := Check{
		Name: "it", Build: [][]string{{"go", "test", "-c"}}, Run: [][]string{{"{out}/it.test"}, {"b"}},
		Dir: "sub", Env: map[string]string{"A": "1"}, TimeoutSeconds: 60,
		Restore: []string{"integration/**", "**/*_test.go"}, Remove: []string{"go.work"}, Services: []string{"db"},
	}
	root := c.Plan("")
	if root.Run[0].Dir != "sub" || root.Build[0].Dir != "sub" || root.Run[1].Env["A"] != "1" || root.TimeoutSeconds != 60 {
		t.Fatalf("root plan %+v", root)
	}
	if want := []string{"integration/**", "**/*_test.go", "**/workspace.md"}; !slices.Equal(root.Restore, want) {
		t.Fatalf("restore %v", root.Restore)
	}
	nested := c.Plan("web")
	if nested.Run[0].Dir != "web/sub" {
		t.Fatalf("dir %q", nested.Run[0].Dir)
	}
	// An anchored pattern moves under the directory; a wide one stays.
	if want := []string{"web/integration/**", "**/*_test.go", "**/workspace.md"}; !slices.Equal(nested.Restore, want) {
		t.Fatalf("nested restore %v", nested.Restore)
	}
	if !slices.Equal(nested.Remove, []string{"web/go.work"}) || !slices.Equal(nested.Services, []string{"db"}) {
		t.Fatalf("nested %+v", nested)
	}
	nested.Run[0].Env["A"] = "2"
	if c.Env["A"] != "1" {
		t.Error("plan shares the check's env")
	}
	plain := okCheck("p").Plan("")
	if plain.Run[0].Dir != "" || !slices.Equal(plain.Restore, []string{"**/workspace.md"}) {
		t.Fatalf("plain %+v", plain)
	}
}

func TestMerge(t *testing.T) {
	root := File{Path: "workspace.md", Checks: []Check{okCheck("lint"), okCheck("go-test"), okCheck("mine")}}
	web := File{Path: "web/workspace.md", Checks: []Check{okCheck("lint"), okCheck("test")}}
	out, notes := Merge([]File{web, root}, []string{"go-test", "test-web"}, []string{"mine"})
	var names []string
	for _, n := range out {
		names = append(names, n.Name)
	}
	if want := []string{"lint", "lint-web"}; !slices.Equal(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	if out[0].Dir != "" || out[1].Dir != "web" {
		t.Fatalf("dirs %q %q", out[0].Dir, out[1].Dir)
	}
	joined := strings.Join(notes, "\n")
	for _, w := range []string{
		"workspace.md: checks.go-test: an ecosystem ships a check of this name; name it differently (only your own configuration replaces a shipped check)",
		"web/workspace.md: checks.test: an ecosystem ships",
		"workspace.md: checks.mine: dropped: the configuration's check of this name is in force",
	} {
		if !strings.Contains(joined, w) {
			t.Errorf("notes lack %q:\n%s", w, joined)
		}
	}
}

func TestMergeCollisionAfterSlugging(t *testing.T) {
	a := File{Path: "a-b/workspace.md", Checks: []Check{okCheck("lint")}}
	b := File{Path: "a/b/workspace.md", Checks: []Check{okCheck("lint")}}
	out, notes := Merge([]File{b, a}, nil, nil)
	if len(out) != 2 || out[0].Name != "lint-a-b" || out[1].Name == "lint-a-b" || !NameRE.MatchString(out[1].Name) {
		t.Fatalf("out = %+v", out)
	}
	if out[0].File.Path != "a-b/workspace.md" || len(notes) != 1 {
		t.Fatalf("notes %v path %s", notes, out[0].File.Path)
	}
	// Deterministic.
	again, _ := Merge([]File{a, b}, nil, nil)
	if again[1].Name != out[1].Name {
		t.Error("not deterministic")
	}
}

func TestMergeLongNamesFit(t *testing.T) {
	long := strings.Repeat("x", 39)
	f := File{Path: "some/deep/dir/workspace.md", Checks: []Check{okCheck(long)}}
	out, _ := Merge([]File{f}, nil, nil)
	if len(out) != 1 || len(out[0].Name) > 40 || !NameRE.MatchString(out[0].Name) {
		t.Fatalf("%+v", out)
	}
}

func TestFind(t *testing.T) {
	fsys := fstest.MapFS{
		"workspace.md":                {Data: []byte("x")},
		"web/workspace.md":            {Data: []byte("x")},
		"node_modules/a/workspace.md": {Data: []byte("x")},
		"big/workspace.md":            {Data: []byte(strings.Repeat("x", 300<<10))},
		"link/workspace.md":           {Data: []byte("x"), Mode: fs.ModeSymlink},
		"workspace.md.bak":            {Data: []byte("x")},
	}
	paths, rep, err := Find(context.Background(), fsys, FindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"workspace.md", "web/workspace.md"}; !slices.Equal(paths, want) {
		t.Fatalf("paths = %v", paths)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Path != "big/workspace.md" {
		t.Fatalf("report %+v", rep)
	}
	paths, rep, _ = Find(context.Background(), fsys, FindOptions{MaxFiles: 1})
	if len(paths) != 1 || len(rep.Skipped) != 2 {
		t.Fatalf("%v %+v", paths, rep)
	}
}

func TestBodyBlock(t *testing.T) {
	f := File{Body: "Run lint.\r\n\x1b[31mred\u202e evil\u200b\n\n\tindented  \nsecond"}
	got := BodyBlock(f, 4096)
	want := "  | Run lint.\n  | [31mred evil\n  | \n  |  indented\n  | second"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := BodyBlock(File{Body: "aaaa\nbbbb\ncccc"}, 10); got != "  | aaaa\n  | bbbb" {
		t.Fatalf("clipped %q", got)
	}
	if got := BodyBlock(File{Body: " \n\n"}, 10); got != "" {
		t.Fatalf("blank %q", got)
	}
	for _, l := range strings.Split(BodyBlock(File{Body: "a\n## Place\nb"}, 100), "\n") {
		if !strings.HasPrefix(l, "  | ") {
			t.Errorf("line %q lacks the prefix", l)
		}
	}
}

func TestMergeSettlesTheRootFirst(t *testing.T) {
	root := File{Path: "workspace.md", Checks: []Check{okCheck("lint-web")}}
	web := File{Path: "web/workspace.md", Checks: []Check{okCheck("lint")}}
	out, notes := Merge([]File{web, root}, nil, nil)
	if len(out) != 2 || out[0].Name != "lint-web" || out[0].Dir != "" {
		t.Fatalf("out = %+v", out)
	}
	if out[1].Name == "lint-web" || !strings.HasPrefix(out[1].Name, "lint-web-") || out[1].Dir != "web" {
		t.Fatalf("nested name %q", out[1].Name)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "web/workspace.md: checks.lint: another check had the name") {
		t.Fatalf("notes = %v", notes)
	}
}
