package lsp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// A tsconfig.json is read here for what tsserver does not tell: which other
// configs it names, what path aliases it or what it extends gives, and
// why one cannot be read. Every name is relative to the workspace root; the
// files are untrusted project text.

// maxTSExtends bounds the configs read for one config and what it extends.
const maxTSExtends = 16

// A tsConfigFile is what one config file says, with what it extends.
type tsConfigFile struct {
	refs     []string // the configs it references
	paths    []string // the patterns of its path aliases
	bases    []string // the directories its baseUrl names
	extended []string // the config files it extends
	problem  string   // why not all of it could be read
}

// aliased says whether the config gives paths or baseUrl.
func (c *tsConfigFile) aliased() bool { return len(c.paths)+len(c.bases) > 0 }

// stripJSON makes a config file, which may have comments and trailing
// commas, JSON.
func stripJSON(b []byte) []byte {
	out := make([]byte, 0, len(b))
	// str copies the string that starts at i and returns where it ends.
	str := func(src []byte, i int, into *[]byte) int {
		*into = append(*into, src[i])
		for i++; i < len(src); i++ {
			*into = append(*into, src[i])
			if src[i] == '\\' && i+1 < len(src) {
				i++
				*into = append(*into, src[i])
				continue
			}
			if src[i] == '"' {
				break
			}
		}
		return i
	}
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			i = str(b, i, &out)
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '/':
			for i+1 < len(b) && b[i+1] != '\n' {
				i++
			}
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '*':
			for i += 2; i+1 < len(b) && (b[i] != '*' || b[i+1] != '/'); i++ {
			}
			i++
			out = append(out, ' ')
		default:
			out = append(out, b[i])
		}
	}
	clean := make([]byte, 0, len(out))
	comma := -1 // where in clean a comma is that nothing has followed
	for i := 0; i < len(out); i++ {
		switch c := out[i]; c {
		case '"':
			comma = -1
			i = str(out, i, &clean)
		case ' ', '\t', '\r', '\n':
			clean = append(clean, c)
		case '}', ']':
			if comma >= 0 {
				clean[comma] = ' '
			}
			comma = -1
			clean = append(clean, c)
		default:
			comma = -1
			if c == ',' {
				comma = len(clean)
			}
			clean = append(clean, c)
		}
	}
	return clean
}

// tsOwn is what one file says itself.
type tsOwn struct {
	extends, refs, paths []string
	base                 string
}

// readOwn reads one config file.
func (s *server) readOwn(rel string) (tsOwn, error) {
	var own tsOwn
	b, err := s.readFile(rel)
	if err != nil {
		return own, err
	}
	var top struct {
		Extends    json.RawMessage `json:"extends"`
		References []struct {
			Path string `json:"path"`
		} `json:"references"`
		CompilerOptions struct {
			Paths   map[string]json.RawMessage `json:"paths"`
			BaseURL string                     `json:"baseUrl"`
		} `json:"compilerOptions"`
	}
	err = json.Unmarshal(stripJSON(b), &top)
	var one string
	if json.Unmarshal(top.Extends, &one) == nil && one != "" {
		own.extends = []string{one}
	} else {
		_ = json.Unmarshal(top.Extends, &own.extends)
	}
	for _, r := range top.References {
		own.refs = append(own.refs, r.Path)
	}
	own.paths, own.base = slices.Sorted(maps.Keys(top.CompilerOptions.Paths)), top.CompilerOptions.BaseURL
	return own, err
}

func (s *server) isFile(rel string) bool {
	if !fs.ValidPath(rel) {
		return false
	}
	info, err := fs.Stat(s.m.ws.FS(), rel)
	return err == nil && !info.IsDir()
}

// extendedFile finds the file a config in dir names by extends. relative is
// false for a package's, which is missing only until it is installed.
func (s *server) extendedFile(dir, name string) (file string, relative, found bool) {
	try := func(base string) (string, bool) {
		for _, tail := range []string{"", ".json", "/tsconfig.json"} {
			if s.isFile(base + tail) {
				return base + tail, true
			}
		}
		return "", false
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
		file, found = try(path.Join(dir, name))
		return file, true, found
	}
	for d := dir; ; d = path.Dir(d) {
		if file, found = try(path.Join(d, "node_modules", name)); found {
			return file, false, true
		}
		if d == "." || d == "/" {
			return "", false, false
		}
	}
}

// readConfig reads a config file with all it extends.
func (s *server) readConfig(rel string) *tsConfigFile {
	c := &tsConfigFile{}
	problem := func(format string, args ...any) {
		if c.problem == "" {
			c.problem = fmt.Sprintf(format, args...)
		}
	}
	reads := 0
	var walk func(rel string, stack []string)
	walk = func(rel string, stack []string) {
		if reads++; reads > maxTSExtends {
			problem("extends more than %d configs", maxTSExtends)
			return
		}
		own, err := s.readOwn(rel)
		if err != nil {
			problem("%s cannot be read: %v", rel, err)
		}
		dir := path.Dir(rel)
		c.paths = append(c.paths, own.paths...)
		if own.base != "" {
			c.bases = append(c.bases, path.Join(dir, own.base))
		}
		stack = append(stack, rel)
		for _, name := range own.extends {
			base, relative, found := s.extendedFile(dir, name)
			switch {
			case !found && relative:
				problem("extends %s, which is not there", gist(name))
			case !found:
			case slices.Contains(stack, base):
				problem("extends itself")
			default:
				c.extended = append(c.extended, base)
				walk(base, stack)
			}
		}
		if len(stack) > 1 {
			return // what a base references is not inherited
		}
		for _, r := range own.refs {
			ref := path.Join(dir, r)
			if !s.isFile(ref) {
				ref = path.Join(ref, "tsconfig.json")
			}
			if s.isFile(ref) {
				c.refs = append(c.refs, ref)
			} else {
				problem("references %s, which is not there", gist(r))
			}
		}
	}
	walk(rel, nil)
	return c
}
