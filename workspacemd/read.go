package workspacemd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ChristopherDavenport/agentecosystem/internal/naming"
	"github.com/ChristopherDavenport/agentecosystem/project"
)

// MaxInputBytes is the largest file Read takes. It is checked before the
// file is parsed.
const MaxInputBytes = 256 << 10

// maxDepth is the deepest nesting of the front matter.
const maxDepth = 16

// Read reads the workspace.md in data, whose slash path within its tree is
// path, into a project.File, validated with project.File.Validate and its
// default options. The notes are what Validate and the reader dropped or
// changed; the error joins every refusal, none quoting a value. On an error
// the File is the zero value.
func Read(path string, data []byte) (project.File, []string, error) {
	shown := naming.SafePath(path)
	fail := func(err error) (project.File, []string, error) { return project.File{}, nil, err }
	if len(data) > MaxInputBytes {
		return fail(fmt.Errorf("%s: the file is %d bytes, at most %d", shown, len(data), MaxInputBytes))
	}
	sum := sha256.Sum256(data)
	f := project.File{Path: path, Hash: hex.EncodeToString(sum[:])}

	front, body, hasFront, err := split(shown, data)
	if err != nil {
		return fail(err)
	}
	f.Body = body
	if !hasFront {
		notes, err := f.Validate(project.Options{})
		if err != nil {
			return fail(err)
		}
		return f, notes, nil
	}

	r := &reader{path: shown}
	root, err := r.parse(front)
	if err != nil {
		return fail(err)
	}
	if root != nil {
		if errs := r.hazards(root); len(errs) > 0 {
			return fail(errors.Join(errs...))
		}
		r.document(&f, root)
	}
	if len(r.errs) > 0 {
		return fail(errors.Join(r.errs...))
	}
	notes, err := f.Validate(project.Options{})
	if err != nil {
		return fail(err)
	}
	return f, append(r.notes, notes...), nil
}

// split separates the front matter from the body. Line endings may be
// CRLF; the body is returned with LF endings, without the blank lines
// before and the white space after it.
func split(path string, data []byte) (front []byte, body string, hasFront bool, err error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if lines[0] != "---" {
		if strings.HasPrefix(lines[0], "---") && strings.Trim(lines[0][3:], " \t") == "" {
			return nil, "", false, fmt.Errorf("%s: the front matter opening line has trailing space", path)
		}
		return nil, tidyBody(text), false, nil
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			return []byte(strings.Join(lines[1:i], "\n")), tidyBody(strings.Join(lines[i+1:], "\n")), true, nil
		}
	}
	return nil, "", false, fmt.Errorf("%s: the front matter opened on line 1 is never closed by a line holding only ---", path)
}

func tidyBody(s string) string {
	return strings.TrimRight(strings.TrimLeft(s, "\n"), " \t\n")
}

type reader struct {
	path  string
	errs  []error
	notes []string
}

// failAt records a refusal at the key path and line.
func (r *reader) failAt(keyPath string, line int, format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: %s: line %d: %s", r.path, safeKeyPath(keyPath), line, fmt.Sprintf(format, args...)))
}

// safeKeyPath prints a dotted key path with every component that is not a
// plain key as <key>: the keys are the file's text.
func safeKeyPath(kp string) string {
	if kp == "front matter" {
		return kp
	}
	parts := strings.Split(kp, ".")
	for i, p := range parts {
		parts[i] = naming.SafeKey(p)
	}
	return strings.Join(parts, ".")
}

var yamlLinePattern = regexp.MustCompile(`line ([0-9]+)`)

// yamlLine is " (line N)" for the first line a YAML library's error names, and
// "" when it names none: the library's text may quote the file, which an
// error here never does. The lines are the front matter's, so the file's are
// one more.
func yamlLine(err error) string {
	if m := yamlLinePattern.FindStringSubmatch(err.Error()); m != nil {
		var n int
		fmt.Sscan(m[1], &n)
		return fmt.Sprintf(" (line %d)", n+1)
	}
	return ""
}

// parse is the one document of the front matter as a node: nil for an empty
// one.
func (r *reader) parse(front []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(front))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: the front matter is not valid YAML%s", r.path, yamlLine(err))
	}
	var more yaml.Node
	switch err := dec.Decode(&more); {
	case err == nil:
		return nil, fmt.Errorf("%s: more than one document in the front matter", r.path)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("%s: more than one document in the front matter, and the second is not valid YAML%s", r.path, yamlLine(err))
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, nil
	}
	if isNull(doc.Content[0]) {
		return nil, nil
	}
	return doc.Content[0], nil
}

var allowedTags = map[string]bool{
	"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true, "!!map": true, "!!seq": true,
}

// hazards reports every property of the YAML that is refused whatever the
// keys: aliases, anchors, merge keys, custom tags, keys that are not
// strings, repeated keys and depth.
func (r *reader) hazards(root *yaml.Node) []error {
	var errs []error
	deep := false
	var walk func(n *yaml.Node, depth int)
	walk = func(n *yaml.Node, depth int) {
		if depth > maxDepth {
			if !deep {
				errs = append(errs, fmt.Errorf("%s: nesting deeper than %d (line %d)", r.path, maxDepth, n.Line+1))
				deep = true
			}
			return
		}
		at := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("%s: "+format+" (line %d)", append(append([]any{r.path}, args...), n.Line+1)...))
		}
		if n.Kind == yaml.AliasNode {
			at("an alias is not read")
			return
		}
		if n.Anchor != "" {
			at("an anchor is not read")
		}
		if n.Style&yaml.TaggedStyle != 0 && !allowedTags[n.Tag] {
			at("a tag is not read")
		}
		switch n.Kind {
		case yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c, depth+1)
			}
		case yaml.MappingNode:
			seen := map[string]bool{}
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i]
				switch {
				case k.Kind == yaml.AliasNode:
					walk(k, depth+1)
				case k.Tag == "!!merge" || (k.Kind == yaml.ScalarNode && k.Value == "<<" && k.Tag != "!!str"):
					errs = append(errs, fmt.Errorf("%s: a merge key (<<) is not read (line %d)", r.path, k.Line+1))
				case k.Kind != yaml.ScalarNode || k.Tag != "!!str":
					errs = append(errs, fmt.Errorf("%s: a mapping key that is not a string is not read (line %d)", r.path, k.Line+1))
				case seen[k.Value]:
					errs = append(errs, fmt.Errorf("%s: a key is repeated (line %d)", r.path, k.Line+1))
				default:
					seen[k.Value] = true
					walk(k, depth+1)
				}
				walk(n.Content[i+1], depth+1)
			}
		}
	}
	walk(root, 1)
	return errs
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }
func isStr(n *yaml.Node) bool  { return n.Kind == yaml.ScalarNode && n.Tag == "!!str" }

type pair struct {
	key  string
	k, v *yaml.Node
}

func pairs(n *yaml.Node) []pair {
	var out []pair
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, pair{n.Content[i].Value, n.Content[i], n.Content[i+1]})
	}
	return out
}

// notAllowed is the reasons for keys a person might try.
var notAllowed = func() map[string]string {
	m := map[string]string{}
	for _, k := range []string{"image", "network", "hosts", "fetch", "cache", "caches", "secrets", "limits", "memory", "cpus", "privileged", "volumes", "ports"} {
		m[k] = "not something a project file may set"
	}
	for _, k := range []string{"baseline", "carry"} {
		m[k] = "not built yet"
	}
	return m
}()

// unknown refuses a key that is not on the list.
func (r *reader) unknown(keyPath string, p pair) {
	why, ok := notAllowed[p.key]
	if !ok {
		why = "not a key this reader knows"
	}
	r.failAt(keyPath, p.k.Line+1, "%s", why)
}

// mapping is n as a mapping, or a refusal at keyPath.
func (r *reader) mapping(keyPath string, n *yaml.Node) ([]pair, bool) {
	if n.Kind != yaml.MappingNode {
		r.failAt(keyPath, n.Line+1, "must be a mapping")
		return nil, false
	}
	return pairs(n), true
}

func (r *reader) str(keyPath string, n *yaml.Node) (string, bool) {
	if !isStr(n) {
		r.failAt(keyPath, n.Line+1, "must be a string (quote it if it is not one)")
		return "", false
	}
	return n.Value, true
}

func (r *reader) strList(keyPath string, n *yaml.Node) ([]string, bool) {
	if n.Kind != yaml.SequenceNode {
		r.failAt(keyPath, n.Line+1, "must be a list of strings")
		return nil, false
	}
	out := make([]string, 0, len(n.Content))
	ok := true
	for _, c := range n.Content {
		if !isStr(c) {
			r.failAt(keyPath, c.Line+1, "an entry is not a string (quote it if it is not one)")
			ok = false
			continue
		}
		out = append(out, c.Value)
	}
	return out, ok
}

// document reads the root mapping.
func (r *reader) document(f *project.File, root *yaml.Node) {
	ps, ok := r.mapping("front matter", root)
	if !ok {
		return
	}
	for _, p := range ps {
		switch p.key {
		case "checks":
			r.checks(f, p.v)
		case "services":
			r.services(f, p.v)
		case "language_servers":
			r.languageServers(f, p.v)
		default:
			r.unknown(p.key, p)
		}
	}
}

func (r *reader) services(f *project.File, n *yaml.Node) {
	ps, ok := r.mapping("services", n)
	if !ok {
		return
	}
	for _, p := range ps {
		if p.key != "file" {
			r.unknown("services."+p.key, p)
			continue
		}
		if s, ok := r.str("services.file", p.v); ok {
			f.ServicesFile = s
		}
	}
}

func (r *reader) languageServers(f *project.File, n *yaml.Node) {
	ps, ok := r.mapping("language_servers", n)
	if !ok {
		return
	}
	for _, p := range ps {
		kp := "language_servers." + p.key
		inner, ok := r.mapping(kp, p.v)
		if !ok {
			continue
		}
		ls := project.LanguageServer{Ecosystem: p.key}
		for _, q := range inner {
			if q.key != "command" {
				r.unknown(kp+"."+q.key, q)
				continue
			}
			if cmd, ok := r.strList(kp+".command", q.v); ok {
				ls.Command = cmd
			}
		}
		f.LanguageServers = append(f.LanguageServers, ls)
	}
}

func (r *reader) checks(f *project.File, n *yaml.Node) {
	ps, ok := r.mapping("checks", n)
	if !ok {
		return
	}
	for _, p := range ps {
		kp := "checks." + p.key
		inner, ok := r.mapping(kp, p.v)
		if !ok {
			continue
		}
		c := project.Check{Name: p.key}
		for _, q := range inner {
			r.checkKey(&c, kp, q)
		}
		f.Checks = append(f.Checks, c)
	}
}

func (r *reader) checkKey(c *project.Check, kp string, q pair) {
	kq := kp + "." + q.key
	switch q.key {
	case "description":
		c.Description, _ = r.str(kq, q.v)
	case "dir":
		c.Dir, _ = r.str(kq, q.v)
	case "reader":
		c.Reader, _ = r.str(kq, q.v)
	case "run":
		c.Run, _ = r.commands(kq, q.v)
	case "build":
		c.Build, _ = r.commands(kq, q.v)
	case "restore":
		c.Restore, _ = r.strList(kq, q.v)
	case "remove":
		c.Remove, _ = r.strList(kq, q.v)
	case "services":
		c.Services, _ = r.strList(kq, q.v)
	case "env":
		c.Env = r.env(kq, q.v)
	case "timeout":
		c.TimeoutSeconds, _ = r.timeout(kq, q.v)
	default:
		r.unknown(kq, q)
	}
}

// commands reads one command (a list of strings) or several (a list of
// lists of strings).
func (r *reader) commands(kp string, n *yaml.Node) ([][]string, bool) {
	if n.Kind == yaml.ScalarNode {
		r.failAt(kp, n.Line+1, "write the command as a list of arguments")
		return nil, false
	}
	if n.Kind != yaml.SequenceNode {
		r.failAt(kp, n.Line+1, "must be a list of arguments, or a list of such lists")
		return nil, false
	}
	nested := 0
	for _, c := range n.Content {
		if c.Kind == yaml.SequenceNode {
			nested++
		}
	}
	switch {
	case nested == 0:
		argv, ok := r.strList(kp, n)
		if len(argv) == 0 {
			return nil, ok
		}
		return [][]string{argv}, ok
	case nested == len(n.Content):
		var out [][]string
		ok := true
		for _, c := range n.Content {
			argv, k := r.strList(kp, c)
			ok = ok && k
			out = append(out, argv)
		}
		return out, ok
	default:
		r.failAt(kp, n.Line+1, "mixes arguments and lists of arguments; write one command or a list of commands")
		return nil, false
	}
}

// envTags are the kinds of scalar an env value may be; a timestamp or
// binary is refused, a null too.
var envTags = map[string]bool{"!!str": true, "!!int": true, "!!float": true, "!!bool": true}

func (r *reader) env(kp string, n *yaml.Node) map[string]string {
	ps, ok := r.mapping(kp, n)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(ps))
	for _, p := range ps {
		if p.v.Kind != yaml.ScalarNode || !envTags[p.v.Tag] {
			r.failAt(kp, p.v.Line+1, "a variable's value must be a string, number or boolean")
			continue
		}
		out[p.key] = p.v.Value
	}
	return out
}

// timeout reads a Go-style duration of whole seconds, or an integer of
// seconds. A number too large for an int is clamped, so the cap refuses that
// check and the file is read.
func (r *reader) timeout(kp string, n *yaml.Node) (int, bool) {
	if n.Kind != yaml.ScalarNode {
		r.failAt(kp, n.Line+1, "must be a duration such as 90s or 5m, or an integer of seconds")
		return 0, false
	}
	if n.Tag == "!!int" {
		var v int64
		if err := n.Decode(&v); err != nil {
			return math.MaxInt32, true
		}
		if v < 0 {
			r.failAt(kp, n.Line+1, "must not be negative")
			return 0, false
		}
		return int(min(v, math.MaxInt32)), true
	}
	if !isStr(n) {
		r.failAt(kp, n.Line+1, "must be a duration such as 90s or 5m, or an integer of seconds")
		return 0, false
	}
	d, err := time.ParseDuration(n.Value)
	switch {
	case err != nil:
		r.failAt(kp, n.Line+1, "not a duration such as 90s or 5m")
		return 0, false
	case d < 0:
		r.failAt(kp, n.Line+1, "must not be negative")
		return 0, false
	case d%time.Second != 0:
		r.failAt(kp, n.Line+1, "must be a whole number of seconds")
		return 0, false
	}
	return int(min(d/time.Second, math.MaxInt32)), true
}
