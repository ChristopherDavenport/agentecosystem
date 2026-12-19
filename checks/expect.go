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
// reading the person's test files as the tree had them. Both fields are
// untrusted project text.
type Expected struct {
	// Package is the import path `go test -json` reports the package
	// under: the module path of the go.mod joined with the directory. The
	// external test package of a directory (package x_test) reports under
	// the same path.
	Package string `json:"package"`
	// Tests are the top-level test functions (func TestXxx(*testing.T))
	// of the package, sorted.
	Tests []string `json:"tests"`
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
	}
	return out, nil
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
		note("%d tests in files a default build may not include (a build constraint or a GOOS/GOARCH file name, such as %s) are not expected", excluded, strings.Join(excludedFiles, ", "))
	}
	out := make([]Expected, 0, len(byPkg))
	for pkg, set := range byPkg {
		tests := make([]string, 0, len(set))
		for t := range set {
			tests = append(tests, t)
		}
		slices.Sort(tests)
		out = append(out, Expected{Package: pkg, Tests: tests})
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

// Judge holds a run to the tests expected of it. An expected test must be
// reported as passed or skipped; one the run never reported (a TestMain
// that does not run the tests, an os.Exit in an init, a test file that
// was deleted) is in missing, and one reported as failed is in failed,
// both as "package.Test" in the order of expect. Only top-level tests are
// compared, as the reader lists only those. A summary whose Ran was cut
// (Truncated) may name tests missing that did run: the caller should
// treat that as not proven.
func Judge(expect []Expected, s reader.Summary) (missing, failed []string) {
	type key struct{ pkg, test string }
	seen := map[key]string{}
	for _, r := range s.Ran {
		k := key{r.Package, r.Test}
		if seen[k] == reader.OutcomeFail || r.Outcome == reader.OutcomeFail {
			seen[k] = reader.OutcomeFail
			continue
		}
		seen[k] = r.Outcome
	}
	for _, e := range expect {
		for _, t := range e.Tests {
			switch seen[key{e.Package, t}] {
			case reader.OutcomePass, reader.OutcomeSkip:
			case reader.OutcomeFail:
				failed = append(failed, e.Package+"."+t)
			default:
				missing = append(missing, e.Package+"."+t)
			}
		}
	}
	return missing, failed
}
