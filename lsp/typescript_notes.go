package lsp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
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
