package lsp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// A tsconfig.json is read here for what tsserver does not tell: which other
// configs it names, which files one that tsserver cannot be asked to load
// would hold and where its path aliases lead, and why one cannot be read.
// Every name is relative to the workspace root; the files are untrusted
// project text.

const (
	// maxTSExtends bounds the chain of configs one extends.
	maxTSExtends = 16
	// maxTSPatterns bounds the names of each of include, exclude and files
	// that are matched, and maxTSStars the "**" of one pattern, since
	// matching takes time that grows with each.
	maxTSPatterns = 100
	maxTSStars    = 4
)

// A tsConfigFile is what one config file says, with what it extends.
type tsConfigFile struct {
	rel  string
	refs []string // the configs it references
	// include, exclude and files are patterns and names. given is false
	// when neither it nor what it extends names any, which TypeScript takes
	// as every file below it; empty when they name none, as a config that
	// only references others does.
	include, exclude, files []string
	given, empty            bool
	paths                   map[string][]string // path aliases, to targets
	baseURL                 *string
	extended                []string // the config files it extends
	problem                 string   // why not all of it could be read
}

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
	extends                 []string
	include, exclude, files *[]string
	paths                   map[string][]string
	baseURL                 *string
	refs                    []string
}

// readOwn reads one config file. A field of the wrong type is left out.
func (s *server) readOwn(rel string) (tsOwn, error) {
	var own tsOwn
	b, err := s.readFile(rel)
	if err != nil {
		return own, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(stripJSON(b), &top); err != nil {
		return own, err
	}
	var bad []string
	read := func(name string, raw json.RawMessage, into any) bool {
		if len(raw) == 0 {
			return false
		}
		if json.Unmarshal(raw, into) != nil {
			bad = append(bad, name)
			return false
		}
		return true
	}
	var one string
	if json.Unmarshal(top["extends"], &one) == nil && one != "" {
		own.extends = []string{one}
	} else {
		read("extends", top["extends"], &own.extends)
	}
	for name, into := range map[string]**[]string{"include": &own.include, "exclude": &own.exclude, "files": &own.files} {
		var list []string
		if read(name, top[name], &list) {
			*into = &list
		}
	}
	var refs []struct {
		Path string `json:"path"`
	}
	if read("references", top["references"], &refs) {
		for _, r := range refs {
			own.refs = append(own.refs, r.Path)
		}
	}
	var options map[string]json.RawMessage
	if read("compilerOptions", top["compilerOptions"], &options) {
		read("paths", options["paths"], &own.paths)
		var base string
		if read("baseUrl", options["baseUrl"], &base) {
			own.baseURL = &base
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return own, fmt.Errorf("%s of the wrong type", strings.Join(bad, ", "))
	}
	return own, nil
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
	try := func(base string, tails ...string) (string, bool) {
		for _, tail := range tails {
			if s.isFile(base + tail) {
				return base + tail, true
			}
		}
		return "", false
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
		file, found = try(path.Join(dir, name), "", ".json", "/tsconfig.json")
		return file, true, found
	}
	for d := dir; ; d = path.Dir(d) {
		if file, found = try(path.Join(d, "node_modules", name), "", ".json", "/tsconfig.json"); found {
			return file, false, true
		}
		if d == "." || d == "/" {
			return "", false, false
		}
	}
}

// readConfig reads a config file with all it extends.
func (s *server) readConfig(rel string) *tsConfigFile {
	c := &tsConfigFile{rel: rel}
	var include, exclude, files *[]string
	var includeDir, excludeDir, filesDir, pathsDir string
	var paths map[string][]string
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
		stack = append(stack, rel)
		// Later bases override earlier ones, and the file itself them all.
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
		if own.include != nil {
			include, includeDir = own.include, dir
		}
		if own.exclude != nil {
			exclude, excludeDir = own.exclude, dir
		}
		if own.files != nil {
			files, filesDir = own.files, dir
		}
		if own.paths != nil {
			paths, pathsDir = own.paths, dir
		}
		if own.baseURL != nil {
			base := path.Join(dir, *own.baseURL)
			c.baseURL = &base
		}
		if len(stack) == 1 {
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
	}
	walk(rel, nil)

	// ${configDir} in a base stands for the directory of the file read.
	name := func(dir, p string) string {
		if rest, ok := strings.CutPrefix(p, "${configDir}"); ok {
			return path.Join(path.Dir(rel), rest)
		}
		return path.Join(dir, p)
	}
	all := func(list *[]string, dir string) []string {
		var out []string
		if list != nil {
			for _, p := range *list {
				switch {
				case len(out) >= maxTSPatterns:
					problem("has more than %d names in a list", maxTSPatterns)
					return out
				case strings.Count(p, "**") > maxTSStars:
					problem("has a pattern with more than %d \"**\"", maxTSStars)
				default:
					out = append(out, name(dir, p))
				}
			}
		}
		return out
	}
	c.include, c.exclude, c.files = all(include, includeDir), all(exclude, excludeDir), all(files, filesDir)
	c.given = include != nil || files != nil
	c.empty = c.given && len(c.include) == 0 && len(c.files) == 0
	if len(paths) > 0 {
		if c.baseURL != nil {
			pathsDir = *c.baseURL
		}
		c.paths = map[string][]string{}
		for alias, targets := range paths {
			for _, t := range targets {
				c.paths[alias] = append(c.paths[alias], name(pathsDir, t))
			}
		}
	}
	return c
}

// holds says whether the config's project would hold a source.
func (c *tsConfigFile) holds(rel string) bool {
	if slices.Contains(c.files, rel) {
		return true
	}
	if c.empty {
		return false
	}
	parts := strings.Split(rel, "/")
	matches := func(pattern string) bool {
		// A name with no extension and no wildcard is a directory's.
		if last := path.Base(pattern); !strings.ContainsAny(last, "*?") && path.Ext(last) == "" || last == "." {
			pattern = path.Join(pattern, "**", "*")
		}
		// "[" is part of a name here, not the start of a class.
		return matchSegments(strings.Split(strings.ReplaceAll(pattern, "[", `\[`), "/"), parts)
	}
	include := c.include
	if !c.given {
		include = []string{path.Join(path.Dir(c.rel), "**", "*")}
	}
	return slices.ContainsFunc(include, matches) && !slices.ContainsFunc(c.exclude, matches)
}
