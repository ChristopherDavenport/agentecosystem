package checks

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// An Expected is the tests a package is expected to report, found by
// reading the person's test files as the tree had them. Its fields are
// untrusted project text.
type Expected struct {
	// Package is what the run's reader reports the tests under. For Go it
	// is the import path `go test -json` reports the package under: the
	// module path of the go.mod joined with the directory, which the
	// external test package of a directory (package x_test) shares. For
	// Rust it is one integration test binary, "<package>::<target>". For a
	// Node project it is a test file, relative to the tree's root, which is
	// what package reader reports when its Options.Root is the place's root.
	// For Python it is a test file relative to the project, as pytest writes
	// it: "tests.test_a" for tests/test_a.py.
	Package string `json:"package"`
	// Tests are the tests of it, sorted. For Go the top-level test
	// functions (func TestXxx(*testing.T)); for Rust the test functions
	// by their path in the file, "module::name"; for Node the titles from
	// the outermost describe down, joined by " > ".
	Tests []string `json:"tests"`
	// MaySkip are the tests, a sorted subset of Tests, that may be
	// reported skipped without it being a finding: see Judge. For Go,
	// those whose own body (closures and t.Run subtests inside it
	// included) calls a method named Skip, Skipf or SkipNow. For Rust,
	// those whose own attributes say ignore; for Node those the file marks
	// as skipped, todo or failing, and those beside an .only. The list is
	// parallel to Tests, which keeps its shape.
	MaySkip []string `json:"maySkip,omitempty"`
	// Any says the package must have reported at least one test that passed,
	// failed or was allowed to skip, whatever Tests lists: a file of nothing
	// but tests with computed titles is held to having run too.
	Any bool `json:"any,omitempty"`
	// SkipCounts has a skipped test meet Any too, whichever it is. It is so for
	// Python, where why a test skips is not read.
	SkipCounts bool `json:"skipCounts,omitempty"`
}

// Bounds of the scan of the test files.
const (
	maxExpectedNames = 5000
	maxTestFileBytes = 1 << 20
	maxTestFiles     = 2000
	maxScanEntries   = 100000
	maxScanDirs      = 5000
	maxExpectNotes   = 20
	maxModBytes      = 64 << 10
)

var knownOS = []string{"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos"}
var knownArch = []string{"386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le", "ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x", "sparc", "sparc64", "wasm"}

// nameConstrained says whether a test file's name carries a GOOS or
// GOARCH suffix (name_linux_test.go, name_arm64_test.go,
// name_linux_amd64_test.go), so a default build may not include it.
func nameConstrained(file string) bool {
	base := strings.TrimSuffix(strings.TrimSuffix(file, ".go"), "_test")
	parts := strings.Split(base, "_")
	if len(parts) < 2 {
		return false
	}
	last := parts[len(parts)-1]
	if slices.Contains(knownArch, last) {
		return true
	}
	return slices.Contains(knownOS, last)
}

// scanned is what one test file holds.
type scanned struct {
	pkg         string
	tests       []string
	maySkip     map[string]bool
	constrained bool // a //go:build or // +build line
}

// scanTestFile reads the declarations of a Go test file: its package name,
// whether it has a build constraint, and its top-level test functions.
func scanTestFile(name string, src []byte) (scanned, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || f == nil {
		return scanned{}, err
	}
	var out scanned
	out.pkg = f.Name.Name
	for _, cg := range f.Comments {
		if cg.End() > f.Package {
			break
		}
		for _, c := range cg.List {
			t := strings.TrimSpace(c.Text)
			if strings.HasPrefix(t, "//go:build") || strings.HasPrefix(t, "// +build") || strings.HasPrefix(t, "//+build") {
				out.constrained = true
			}
		}
	}
	testing := "testing"
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == "testing" {
			if imp.Name != nil {
				testing = imp.Name.Name
			}
		}
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || !isTestName(fn.Name.Name) {
			continue
		}
		if fn.Type.TypeParams != nil || fn.Type.Results != nil || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
			continue
		}
		star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "T" {
			continue
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != testing {
			continue
		}
		out.tests = append(out.tests, fn.Name.Name)
		if callsSkip(fn.Body) {
			if out.maySkip == nil {
				out.maySkip = map[string]bool{}
			}
			out.maySkip[fn.Name.Name] = true
		}
	}
	return out, nil
}

// callsSkip says whether a body, closures included, calls a method named
// Skip, Skipf or SkipNow on any receiver. A skip made by a helper the
// body calls is not seen: that is the point, since a helper can be
// changed by whoever writes the source.
func callsSkip(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Skip", "Skipf", "SkipNow":
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// isTestName is go test's rule: "Test", then nothing or a character that
// is not a lower-case letter. TestMain is the exception: it is the
// program's entry, not a test.
func isTestName(n string) bool {
	rest, ok := strings.CutPrefix(n, "Test")
	if !ok || n == "TestMain" {
		return false
	}
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(r)
}

// moduleOf reads the module path from a go.mod's text.
func moduleOf(r io.Reader) (string, bool) {
	sc := bufio.NewScanner(io.LimitReader(r, maxModBytes))
	sc.Buffer(make([]byte, 0, 4096), maxModBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		rest, ok := strings.CutPrefix(line, "module")
		if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '"' && rest[0] != '`') {
			continue
		}
		rest = strings.TrimSpace(rest)
		rest = strings.Trim(rest, "\"`")
		if rest != "" {
			return rest, true
		}
	}
	return "", false
}

// expectedTests lists the tests a Go project's test files declare. It
// reads only the go.mod and the *_test.go files under dir, never below a
// nested module, testdata, vendor, or a directory starting with "." or
// "_". Tests in files a default build may not include are left out and
// counted in the notes. When the project has more tests than the bound,
// or cannot be read, the list is empty and a note says the guard is off.
func expectedTests(fsys fs.FS, dir string) ([]Expected, []string) {
	var notes []string
	note := func(format string, args ...any) {
		if len(notes) < maxExpectNotes {
			notes = append(notes, fmt.Sprintf(format, args...))
		}
	}
	off := func(why string) ([]Expected, []string) {
		return nil, []string{"the guard that the person's tests ran is off: " + why}
	}
	modFile, err := fsys.Open(path.Join(dir, "go.mod"))
	if err != nil {
		return off("go.mod cannot be read")
	}
	module, ok := moduleOf(modFile)
	modFile.Close()
	if !ok {
		return off("go.mod has no module line")
	}

	byPkg := map[string]map[string]bool{}
	skipOK := map[string]map[string]bool{}
	total, files, entries, dirs := 0, 0, 0, 0
	excluded := 0
	var excludedFiles []string
	var scan func(d string) (stop string)
	scan = func(d string) string {
		if dirs++; dirs > maxScanDirs {
			return "the project has too many directories"
		}
		name := d
		if name == "" {
			name = "."
		}
		list, cut, err := walk.ReadEntries(fsys, name, maxScanEntries-entries)
		entries += len(list)
		if cut {
			return "the project has too many files to read"
		}
		if err != nil {
			note("%s cannot be read: %v", name, err)
			return ""
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(d, dir), "/")
		for _, e := range list {
			n := e.Name()
			if e.IsDir() {
				if n == "testdata" || n == "vendor" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
					continue
				}
				sub := path.Join(d, n)
				if _, err := fs.Stat(fsys, path.Join(sub, "go.mod")); err == nil {
					continue // a nested module is another project
				}
				if stop := scan(sub); stop != "" {
					return stop
				}
				continue
			}
			if !e.Type().IsRegular() || !strings.HasSuffix(n, "_test.go") || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				continue
			}
			if files++; files > maxTestFiles {
				return "the project has too many test files"
			}
			file := path.Join(d, n)
			src, err := readBounded(fsys, file)
			if err != nil {
				note("%s was not read: %v", file, err)
				continue
			}
			sc, err := scanTestFile(file, src)
			if err != nil {
				note("%s does not parse, so its tests are not expected: %v", file, err)
				continue
			}
			if len(sc.tests) == 0 {
				continue
			}
			if sc.constrained || nameConstrained(n) {
				excluded += len(sc.tests)
				if len(excludedFiles) < 5 {
					excludedFiles = append(excludedFiles, file)
				}
				continue
			}
			pkg := module
			if rel != "" {
				pkg = module + "/" + rel
			}
			if byPkg[pkg] == nil {
				byPkg[pkg] = map[string]bool{}
			}
			if skipOK[pkg] == nil {
				skipOK[pkg] = map[string]bool{}
			}
			for t := range sc.maySkip {
				skipOK[pkg][t] = true
			}
			for _, t := range sc.tests {
				if !byPkg[pkg][t] {
					byPkg[pkg][t] = true
					total++
				}
			}
			if total > maxExpectedNames {
				return "the project has too many tests"
			}
		}
		return ""
	}
	if stop := scan(dir); stop != "" {
		return off(stop)
	}
	if excluded > 0 {
		note("%s in files a default build may not include (a build constraint or a GOOS/GOARCH file name, such as %s) %s not expected", counted(excluded, "test", "tests"), strings.Join(excludedFiles, ", "), pick(excluded, "is", "are"))
	}
	out := make([]Expected, 0, len(byPkg))
	for pkg, set := range byPkg {
		tests := make([]string, 0, len(set))
		for t := range set {
			tests = append(tests, t)
		}
		slices.Sort(tests)
		var may []string
		for _, t := range tests {
			if skipOK[pkg][t] {
				may = append(may, t)
			}
		}
		out = append(out, Expected{Package: pkg, Tests: tests, MaySkip: may})
	}
	slices.SortFunc(out, func(a, b Expected) int { return strings.Compare(a.Package, b.Package) })
	return out, notes
}

func readBounded(fsys fs.FS, name string) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTestFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxTestFileBytes {
		return nil, fmt.Errorf("it is over %d bytes", maxTestFileBytes)
	}
	return b, nil
}

// pick is one of two words by how many there are, and counted the number with
// its noun, so that a note reads right of one as of many.
func pick(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func counted(n int, one, many string) string { return strconv.Itoa(n) + " " + pick(n, one, many) }

// Judge holds a run to the tests expected of it. An expected test must be
// reported as passed. The others are named, as "package.Test" in the
// order of expect:
//
//   - missing: the run never reported it (a TestMain that does not run the
//     tests, an os.Exit in an init, a test file that was deleted);
//   - failed: it was reported as failed;
//   - skipped: it was reported as skipped and its own body, as the
//     person wrote it, has no call to Skip, Skipf or SkipNow, so it does
//     not skip of itself. The test you started with does not do that;
//     something it calls does, and that may be the source the model
//     wrote (if !impl.Ready() { t.Skip() } hides in Ready).
//
// A skip of a test whose own body calls Skip (Expected.MaySkip) is
// accepted. A test the person wrote to skip through a helper is therefore
// a visible false finding, by design: the helper cannot be told from
// source that was changed, so such a test has to say Skip in its own body
// to be trusted when it skips. For Rust a test may be reported skipped
// only if its own attributes say ignore.
//
// A package with Any set that reported no test that passed, failed or was
// allowed to skip is named as missing by its Package alone. A test of a class in
// a Python file is one of the file.
//
// For Go and Rust only top-level tests are compared, as their readers list
// only those; a Node run lists every test. A summary whose Ran was cut (Truncated) may name tests missing
// that did run: the caller should treat that as not proven.
func Judge(expect []Expected, s reader.Summary) (missing, failed, skipped []string) {
	type key struct{ pkg, test string }
	rank := map[string]int{reader.OutcomePass: 1, reader.OutcomeSkip: 2, reader.OutcomeFail: 3}
	seen := map[key]string{}
	for _, r := range s.Ran {
		k := key{r.Package, r.Test}
		if rank[r.Outcome] > rank[seen[k]] {
			seen[k] = r.Outcome
		}
	}
	for _, e := range expect {
		may := map[string]bool{}
		for _, t := range e.MaySkip {
			may[t] = true
		}
		if e.Any && !ran(s, e, may) {
			missing = append(missing, e.Package)
		}
		for _, t := range e.Tests {
			name := e.Package + "." + t
			switch seen[key{e.Package, t}] {
			case reader.OutcomePass:
			case reader.OutcomeSkip:
				if !may[t] {
					skipped = append(skipped, name)
				}
			case reader.OutcomeFail:
				failed = append(failed, name)
			default:
				missing = append(missing, name)
			}
		}
	}
	return missing, failed, skipped
}

// ran says whether a package reported a test that passed, failed or was
// allowed to skip.
func ran(s reader.Summary, e Expected, maySkip map[string]bool) bool {
	return slices.ContainsFunc(s.Ran, func(r reader.Result) bool {
		// A Python file's classes report under names of their own, below the file's.
		return (r.Package == e.Package || e.SkipCounts && strings.HasPrefix(r.Package, e.Package+".")) &&
			(r.Outcome == reader.OutcomePass || r.Outcome == reader.OutcomeFail || r.Outcome == reader.OutcomeSkip && (e.SkipCounts || maySkip[r.Test]))
	})
}
