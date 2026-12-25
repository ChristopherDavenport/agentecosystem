package lsp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// What TypeScript answers is true of what it can see. These say, beside an
// answer, when that is less than the project.

type tsPackage struct {
	Name            string            `json:"name"`
	Main            json.RawMessage   `json:"main"`
	Types           json.RawMessage   `json:"types"`
	Typings         json.RawMessage   `json:"typings"`
	Exports         json.RawMessage   `json:"exports"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func (s *server) readPackage(rel string) (p tsPackage, ok bool) {
	b, err := s.readFile(rel)
	if err != nil {
		return p, false
	}
	return p, json.Unmarshal(b, &p) == nil
}

// tsAbove lists the directories from that of file up to the pair's, relative
// to the workspace root, "." for the root itself.
func (s *server) tsAbove(file string) []string {
	top := path.Clean(s.pair.Dir)
	var out []string
	for d := path.Dir(file); ; d = path.Dir(d) {
		out = append(out, d)
		if d == top || d == "." || d == "/" {
			return out
		}
	}
}

// installed says whether a node_modules directory is at or above dir, or
// Yarn's plug'n'play, which needs none.
func (s *server) installed(dir string) bool {
	for d := dir; ; d = path.Dir(d) {
		if info, err := fs.Stat(s.m.ws.FS(), path.Join(d, "node_modules")); err == nil && info.IsDir() {
			return true
		}
		if _, err := fs.Stat(s.m.ws.FS(), path.Join(d, ".pnp.cjs")); err == nil {
			return true
		}
		if d == "." || d == "/" {
			return false
		}
	}
}

// tsCaution is what to say beside an answer about file, which may be empty:
// that another TypeScript than the project's answers, or that what the
// project depends on is not installed.
func (s *server) tsCaution(t *tsState, file string) string {
	if t == nil || !t.on.Load() {
		return ""
	}
	t.mu.Lock()
	warning, version, source := t.warning, t.version, t.source
	t.mu.Unlock()
	if file == "" {
		file = path.Join(s.pair.Dir, "package.json")
	}
	var note string
	missing, declared := "", false
	for _, dir := range s.tsAbove(file) {
		p, ok := s.readPackage(path.Join(dir, "package.json"))
		if !ok {
			continue
		}
		declared = declared || p.Dependencies["typescript"] != "" || p.DevDependencies["typescript"] != ""
		if missing == "" && len(p.Dependencies)+len(p.DevDependencies) > 0 && !s.installed(dir) {
			missing = path.Join(dir, "package.json")
		}
	}
	switch {
	case warning != "":
		note = s.describe() + " does not answer with the project's TypeScript: " + warning
	case declared && source != "" && source != "workspace" && source != "user-setting":
		note = fmt.Sprintf("the project's TypeScript is not installed, so %s answers with TypeScript %s of its own", s.describe(), version)
	}
	if missing != "" {
		note = beside(note, fmt.Sprintf("%s lists dependencies and there is no node_modules, so imports of them are not resolved: what is said of them is empty or wrong until they are installed (npm install, or pnpm install)", missing))
	}
	return note
}

// tsUnaliased says, of a file tsserver has in no project of a config file,
// that the path aliases a config above it gives are not applied to it, as
// for a file only a tsconfig.test.json that nothing references names.
func (s *server) tsUnaliased(info tsProjectInfo, file string) string {
	if !strings.HasPrefix(info.ConfigFileName, "/dev/null/") {
		return ""
	}
	for _, dir := range s.tsAbove(file) {
		entries, err := fs.ReadDir(s.m.ws.FS(), dir)
		if err != nil {
			continue
		}
		read := 0
		for _, e := range entries {
			if e.IsDir() || !tsConfigName(e.Name()) || read >= maxTSExtends {
				continue
			}
			read++
			if s.readConfig(path.Join(dir, e.Name())).aliased() {
				return fmt.Sprintf("%s is in no project TypeScript loads for it, so outside a search it is read without the path aliases of %s: imports through them are not resolved, and are reported as not found", file, path.Join(dir, e.Name()))
			}
		}
	}
	return ""
}

// tsBuilt matches an entry point of a package that is build output.
var tsBuilt = regexp.MustCompile(`"(\./)?(dist|build|out)/|\.d\.[mc]?ts"`)

// tsBuiltCaution says, for a search from a file of a package that others in
// the project import through its build output, that TypeScript does not
// trace those uses back to it.
func (q *asked) tsBuiltCaution(l tsListing, file string) {
	s := q.s
	if q.sess.ts == nil {
		return
	}
	for _, dir := range s.tsAbove(file) {
		ownFile := path.Join(dir, "package.json")
		own, ok := s.readPackage(ownFile)
		if !ok || own.Name == "" {
			continue
		}
		if !tsBuilt.Match(slices.Concat(own.Types, own.Typings, own.Main, own.Exports)) {
			return
		}
		if slices.ContainsFunc(l.packages[:min(len(l.packages), maxTSConfigs)], func(rel string) bool {
			p, ok := s.readPackage(rel)
			return ok && rel != ownFile && (p.Dependencies[own.Name] != "" || p.DevDependencies[own.Name] != "")
		}) {
			q.meta.Message = beside(q.meta.Message, fmt.Sprintf("other packages import %s through its built files, which TypeScript does not trace back to this source, so uses in them may be missing", gist(own.Name)))
		}
		return
	}
}

// tsAliasCaution says that a rename stops at an import or export: TypeScript
// renames the local name there and keeps the one others use.
func (q *asked) tsAliasCaution(files []FileEdits) {
	if q.sess.ts == nil {
		return
	}
	for _, f := range files {
		for _, e := range f.Edits {
			if strings.Contains(e.NewText, " as ") {
				q.meta.Message = beside(q.meta.Message, "only a local name is renamed where the symbol is imported or re-exported, which keeps the name it is known by elsewhere; to rename it everywhere, ask at its declaration")
				return
			}
		}
	}
}

// tsFits says whether each of a file's edits, about to be given, replaces
// the old name in the file as it is read now: tsserver may have answered from
// older text. It gives the line of the first that does not. tsserver replaces
// a name and nothing else; other servers may replace more, and are not held
// to this.
func (q *asked) tsFits(lines []string, edits []rawTextEdit, old string) (line int, ok bool) {
	if q.sess.ts == nil || old == "" {
		return 0, true
	}
	for _, e := range edits {
		if got, ok := rangeText(lines, e.Range); !ok || strings.TrimPrefix(got, "#") != old {
			return e.Range.Start.Line + 1, false
		}
	}
	return 0, true
}

// A file in no project is searched without the path aliases of the configs
// above it, which matters only where it imports through one. These bound
// the files read to see; past either, a file is taken to.
const (
	maxTSAliasReads = 200
	maxTSAliasBytes = 16 << 20
)

// tsImport matches what a source imports or re-exports from.
var tsImport = regexp.MustCompile("(?:\\bfrom|\\bimport|\\brequire)\\s*\\(?\\s*[\"'`]([^\"'`\n]+)[\"'`]")

// tsAliased says whether an import's specifier is one a pattern of paths
// names.
func tsAliased(spec, pattern string) bool {
	before, after, wild := strings.Cut(pattern, "*")
	if !wild {
		return spec == pattern
	}
	return len(spec) >= len(before)+len(after) && strings.HasPrefix(spec, before) && strings.HasSuffix(spec, after)
}

// underBase says whether a specifier names a file under a baseUrl.
func (s *server) underBase(base, spec string) bool {
	name := path.Join(base, spec)
	if s.isFile(name) || s.isFile(path.Join(name, "package.json")) {
		return true
	}
	// TypeScript takes "x.js" for the x.ts it is built from.
	switch ext := path.Ext(name); ext {
	case ".js", ".jsx", ".mjs", ".cjs":
		name = strings.TrimSuffix(name, ext)
	}
	return slices.ContainsFunc(tsSourceExts, func(ext string) bool {
		return s.isFile(name+ext) || s.isFile(name+".d"+ext) || s.isFile(path.Join(name, "index"+ext))
	})
}

// A tsAliasRead is what has been read so far for one search.
type tsAliasRead struct{ files, bytes int }

// tsMayHide says whether a source may hold a use that is not found because
// an alias of paths, or of a baseUrl, is not applied to it: whether it
// imports through one.
func (s *server) tsMayHide(file string, paths, bases []string, read *tsAliasRead) bool {
	if read.files >= maxTSAliasReads || read.bytes >= maxTSAliasBytes {
		return true
	}
	text, err := s.readFile(file)
	read.files++
	read.bytes += len(text)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(tsImport.FindAllSubmatch(text, -1), func(m [][]byte) bool {
		spec := string(m[1])
		// A relative one goes through no alias.
		if spec == "." || spec == ".." || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || strings.HasPrefix(spec, "/") {
			return false
		}
		return slices.ContainsFunc(paths, func(p string) bool { return tsAliased(spec, p) }) ||
			slices.ContainsFunc(bases, func(b string) bool { return s.underBase(b, spec) })
	})
}

// tsSayHidden says that files in no project import through aliases that are
// not applied to them, so that uses in them may be missed. A rename, which
// would leave those as they are, says so before anything else.
func (q *asked) tsSayHidden(renaming bool) {
	if len(q.hidden) == 0 {
		return
	}
	named := q.hidden[:min(len(q.hidden), 3)]
	files := gist(strings.Join(named, ", "))
	if more := len(q.hidden) - len(named); more > 0 {
		files += fmt.Sprintf(" and %d more", more)
	}
	why := fmt.Sprintf("%s: in no project, searched without the path aliases of %s, which imports there use", files, q.hiding)
	q.meta.Truncated = true
	if renaming {
		q.meta.Message = "uses may be left unrenamed in " + why + trail(q.meta.Message)
		return
	}
	q.meta.Message = beside(q.meta.Message, "uses may be missing in "+why)
}
