package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// What TypeScript answers is true of what it can see. These say, beside an
// answer, when that is less than the project.

type tsPackage struct {
	Name            string            `json:"name"`
	Main            string            `json:"main"`
	Module          string            `json:"module"`
	Types           string            `json:"types"`
	Typings         string            `json:"typings"`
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

// builtPath says whether a package's entry point is build output, which
// TypeScript does not trace back to the source it was made from.
func builtPath(p string) bool {
	p = strings.TrimPrefix(p, "./")
	first, _, _ := strings.Cut(p, "/")
	if first == "dist" || first == "build" || first == "out" {
		return true
	}
	return strings.HasSuffix(p, ".d.ts") || strings.HasSuffix(p, ".d.mts") || strings.HasSuffix(p, ".d.cts")
}

// exportPaths lists the paths an exports field names.
func exportPaths(raw json.RawMessage, into *[]string) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 8 {
			return
		}
		switch v := v.(type) {
		case string:
			*into = append(*into, v)
		case []any:
			for _, x := range v {
				walk(x, depth+1)
			}
		case map[string]any:
			for _, x := range v {
				walk(x, depth+1)
			}
		}
	}
	walk(v, 0)
}

// builtEntry is the entry point through which a package is imported when
// that is build output, and empty when some entry is a source.
func (p tsPackage) builtEntry() string {
	entries := []string{p.Types, p.Typings, p.Main, p.Module}
	exportPaths(p.Exports, &entries)
	built := ""
	for _, e := range entries {
		switch ext := path.Ext(e); {
		case e == "":
		case builtPath(e):
			if built == "" {
				built = e
			}
		case ext == ".ts" || ext == ".tsx" || ext == ".mts" || ext == ".cts":
			return ""
		}
	}
	return built
}

// tsBuiltCaution says, for a search from a file of a package that others in
// the project import through its build output, that their uses are not
// found.
func (q *asked) tsBuiltCaution(ctx context.Context, file string) {
	s := q.s
	if q.sess.ts == nil {
		return
	}
	var own tsPackage
	ownFile := ""
	for _, dir := range s.tsAbove(file) {
		if p, ok := s.readPackage(path.Join(dir, "package.json")); ok && p.Name != "" {
			own, ownFile = p, path.Join(dir, "package.json")
			break
		}
	}
	entry := own.builtEntry()
	if entry == "" {
		return
	}
	l, err := s.tsFiles(ctx)
	if err != nil {
		return
	}
	others := l.packages[:min(len(l.packages), maxTSConfigs)]
	if slices.ContainsFunc(others, func(rel string) bool {
		if rel == ownFile {
			return false
		}
		p, ok := s.readPackage(rel)
		return ok && (p.Dependencies[own.Name] != "" || p.DevDependencies[own.Name] != "")
	}) {
		q.meta.Message = beside(q.meta.Message, fmt.Sprintf("other packages import %s through its built files (%s), which TypeScript does not trace back to this source, so uses in them may be missing", gist(own.Name), gist(entry)))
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
