package checks

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// What is read of a Node project's lockfile: the workspace members it names,
// and where it installs the runners. No workspace glob is read, so what is
// taken for a member is what the package manager itself would install. The
// lockfile is project text.

const maxLockBytes = 16 << 20

// nodeRunners are the runners that are called by their file in node_modules.
var nodeRunners = []string{"jest", "vitest"}

// A nodeLock is what is read of a lockfile. Paths are relative to the
// lockfile's directory, "" being that directory, and are untrusted.
type nodeLock struct {
	members []string
	// runners says which runners a directory installs (npm) or lists among
	// its dependencies (pnpm).
	runners map[string]map[string]bool
}

func newNodeLock() nodeLock {
	return nodeLock{runners: map[string]map[string]bool{}}
}

func (l *nodeLock) install(dir, runner string) {
	if l.runners[dir] == nil {
		l.runners[dir] = map[string]bool{}
	}
	l.runners[dir][runner] = true
}

// at is the directory a runner is installed in for a member: with npm the
// nearest at or above the member, with pnpm the member when it lists the
// runner and else the root, since pnpm puts nothing else where node looks.
func (l *nodeLock) at(pnpm bool, member, runner string) (string, bool) {
	for d := member; ; {
		if l.runners[d][runner] {
			return d, true
		}
		if d == "" {
			return "", false
		}
		i := strings.LastIndexByte(d, '/')
		if pnpm || i < 0 {
			d = ""
		} else {
			d = d[:i]
		}
	}
}

// readNpmLock reads package-lock.json or npm-shrinkwrap.json. Versions 2 and
// 3 name the members as keys of "packages" without node_modules. Version 1
// has no such key and no workspaces, so it is the root alone.
func readNpmLock(src []byte) (nodeLock, error) {
	d := json.NewDecoder(bytes.NewReader(src))
	l := newNodeLock()
	packages := false
	var old []string // the runners a version 1 lockfile names
	err := jsonKeys(d, func(key string) error {
		switch key {
		case "packages":
			packages = true
			return jsonKeys(d, func(k string) error {
				l.npmPackage(k)
				return jsonPass(d)
			})
		case "dependencies":
			return jsonKeys(d, func(k string) error {
				if slices.Contains(nodeRunners, k) {
					old = append(old, k)
				}
				return jsonPass(d)
			})
		}
		return jsonPass(d)
	})
	if err != nil {
		return nodeLock{}, err
	}
	if !packages {
		for _, r := range old {
			l.install("", r)
		}
	}
	slices.Sort(l.members)
	l.members = slices.Compact(l.members)
	return l, nil
}

// npmPackage takes one key of "packages": the path something is installed
// at, or a member's directory.
func (l *nodeLock) npmPackage(key string) {
	if key == "" {
		return
	}
	segs := strings.Split(key, "/")
	i := slices.Index(segs, "node_modules")
	if i < 0 {
		l.members = append(l.members, key)
		return
	}
	// A runner installed for one directory, not for a package inside another.
	if rest := segs[i+1:]; len(rest) == 1 && slices.Contains(nodeRunners, rest[0]) {
		l.install(strings.Join(segs[:i], "/"), rest[0])
	}
}

// jsonKeys reads an object, giving each key to value, which reads what it
// holds.
func jsonKeys(d *json.Decoder, value func(key string) error) error {
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return errors.New("it is not a JSON object")
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return err
		}
		key, ok := t.(string)
		if !ok {
			return errors.New("it is not a JSON object")
		}
		if err := value(key); err != nil {
			return err
		}
	}
	_, err := d.Token()
	return err
}

func jsonPass(d *json.Decoder) error {
	var skipped json.RawMessage
	return d.Decode(&skipped)
}

var errPnpmLock = errors.New("it has a line the reader of pnpm-lock.yaml does not expect")

// pnpmScanner reads pnpm-lock.yaml by its lines, which pnpm writes in one
// fixed shape; anything else is refused, not guessed at.
type pnpmScanner struct {
	lock    nodeLock
	version string
	// top is the key at the left margin that the lines are under.
	top      string
	importer string
	named    bool   // an importer has been named in this importers block
	section  string // of the importer
	// imports says that the file has an importers block; without one the
	// dependency blocks at the margin are the root's.
	imports  bool
	rootOnly map[string]bool // runners of such blocks
}

// readPnpmLock reads pnpm-lock.yaml of version 6 or 9 by its importers. An
// older one without importers is the root alone.
func readPnpmLock(src []byte) (nodeLock, error) {
	s := &pnpmScanner{lock: newNodeLock(), rootOnly: map[string]bool{}}
	for line := range strings.Lines(string(src)) {
		if err := s.line(strings.TrimRight(line, "\r\n")); err != nil {
			return nodeLock{}, err
		}
	}
	if !s.imports {
		for r := range s.rootOnly {
			s.lock.install("", r)
		}
		return s.lock, nil
	}
	if !strings.HasPrefix(s.version, "6") && !strings.HasPrefix(s.version, "9") {
		return nodeLock{}, errors.New("it is not of lockfile version 6 or 9")
	}
	slices.Sort(s.lock.members)
	s.lock.members = slices.Compact(s.lock.members)
	return s.lock, nil
}

func (s *pnpmScanner) line(line string) error {
	body := strings.TrimLeft(line, " ")
	indent := len(line) - len(body)
	switch {
	case body == "" || strings.HasPrefix(body, "#"):
		return nil
	case indent == 0:
		return s.margin(body)
	case s.top == "importers":
		return s.inImporters(indent, body)
	case indent == 2 && isDependencySection(s.top):
		if name, _, ok := yamlKey(body); ok && slices.Contains(nodeRunners, name) {
			s.rootOnly[name] = true
		}
	}
	return nil
}

func isDependencySection(name string) bool {
	return name == "dependencies" || name == "devDependencies" || name == "optionalDependencies"
}

func (s *pnpmScanner) margin(body string) error {
	if body == "---" {
		// Another document: pnpm keeps what its own tools need in one before
		// the project's.
		s.top, s.imports, s.lock, s.rootOnly = "", false, newNodeLock(), map[string]bool{}
		return nil
	}
	key, value, ok := yamlKey(body)
	if !ok {
		return errPnpmLock
	}
	s.top = key
	switch key {
	case "lockfileVersion":
		s.version = strings.Trim(value, `'"`)
	case "importers":
		if value != "" && value != "{}" {
			return errPnpmLock
		}
		s.imports, s.named = true, false
	}
	return nil
}

func (s *pnpmScanner) inImporters(indent int, body string) error {
	if strings.HasPrefix(body, "\t") {
		return errPnpmLock
	}
	key, value, ok := yamlKey(body)
	if !ok || indent%2 != 0 {
		return errPnpmLock
	}
	switch {
	case indent == 2:
		if value != "" && value != "{}" {
			return errPnpmLock
		}
		s.importer, s.section, s.named = key, "", true
		if key == "." {
			s.importer = ""
		} else {
			s.lock.members = append(s.lock.members, key)
		}
	case !s.named:
		return errPnpmLock
	case indent == 4:
		s.section = key
		switch {
		case isDependencySection(key) || key == "dependenciesMeta" || key == "configDependencies" || key == "packageManagerDependencies":
			if value != "" && value != "{}" {
				return errPnpmLock
			}
		case key != "publishDirectory":
			return errPnpmLock
		}
	case s.section == "":
		return errPnpmLock
	case indent == 6:
		if isDependencySection(s.section) && slices.Contains(nodeRunners, key) {
			s.lock.install(s.importer, key)
		}
	}
	return nil
}

// yamlKey splits "key: value", the key plain or in quotes.
func yamlKey(body string) (key, value string, ok bool) {
	rest := ""
	switch {
	case strings.HasPrefix(body, "'"):
		end := 1
		for {
			i := strings.IndexByte(body[end:], '\'')
			if i < 0 {
				return "", "", false
			}
			end += i + 1
			if end >= len(body) || body[end] != '\'' {
				break
			}
			end++ // a quote written twice is one quote
		}
		key, rest = strings.ReplaceAll(body[1:end-1], "''", "'"), body[end:]
	case strings.HasPrefix(body, `"`):
		i := strings.IndexByte(body[1:], '"')
		if i < 0 || strings.Contains(body[:i+1], `\`) {
			return "", "", false
		}
		key, rest = body[1:i+1], body[i+2:]
	default:
		i := strings.Index(body, ": ")
		if i < 0 {
			if !strings.HasSuffix(body, ":") {
				return "", "", false
			}
			i = len(body) - 1
		}
		key, rest = body[:i], body[i:]
		if key == "" || strings.ContainsAny(key[:1], "[{&*!|>?-") {
			return "", "", false
		}
	}
	rest, ok = strings.CutPrefix(rest, ":")
	if !ok || rest != "" && rest[0] != ' ' {
		return "", "", false
	}
	return key, strings.TrimSpace(rest), true
}
