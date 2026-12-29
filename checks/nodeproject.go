package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// The projects of a Node tree and the packages of each. A project is the
// top-most directory of a nest that has a package.json, and each one below
// with a lockfile of its own: a lockfile is what a place installs from.
// Its packages are itself and the members its lockfile names.

const (
	maxNodeProjects = 100
	maxNodeMembers  = 200
	maxSkipped      = 32
)

// nodeLockfiles are the lockfiles a place can install from, in the order
// they are taken where a project has several.
var nodeLockfiles = []string{"pnpm-lock.yaml", "npm-shrinkwrap.json", "package-lock.json"}

// otherLockfiles make a directory a project of its own too, one that is not
// known how to install.
var otherLockfiles = []string{"yarn.lock", "bun.lock", "bun.lockb"}

// nodeTree reads each directory of the tree once. A symbolic link is neither
// a file nor a directory here, so nothing outside the tree is read, but for a
// link the walk enters (agentworkspace.FollowsDir), which is a directory.
type nodeTree struct {
	fsys   fs.FS
	listed map[string]nodeListing
	// scanned is how much JavaScript has been read as such, over all the
	// tree's projects, and configs what each config said.
	scanned int
	configs map[string]nodeConfigRead
	ignores map[string][]ignoreRule
}

type nodeConfigRead struct {
	value jsLit
	err   error
}

type nodeListing struct {
	entries []fs.DirEntry
	cut     bool
}

func newNodeTree(fsys fs.FS) *nodeTree {
	return &nodeTree{fsys: fsys, listed: map[string]nodeListing{}, configs: map[string]nodeConfigRead{}, ignores: map[string][]ignoreRule{}}
}

func (t *nodeTree) list(dir string) nodeListing {
	if l, ok := t.listed[dir]; ok {
		return l
	}
	name := dir
	if name == "" {
		name = "."
	}
	entries, cut, err := walk.ReadEntries(t.fsys, name, maxScanEntries)
	l := nodeListing{entries: entries, cut: cut || err != nil && !errors.Is(err, fs.ErrNotExist)}
	t.listed[dir] = l
	return l
}

// entry is what a directory holds under a name, nil for nothing. known is
// false when the directory could not be read to its end and the name was not
// seen.
func (t *nodeTree) entry(dir, name string) (e fs.DirEntry, known bool) {
	l := t.list(dir)
	i, ok := slices.BinarySearchFunc(l.entries, name, func(e fs.DirEntry, n string) int { return strings.Compare(e.Name(), n) })
	if !ok {
		return nil, !l.cut
	}
	return l.entries[i], true
}

func (t *nodeTree) isFile(dir, name string) bool {
	e, _ := t.entry(dir, name)
	return e != nil && e.Type().IsRegular()
}

// isDir says whether dir is a directory reached through directories alone.
func (t *nodeTree) isDir(dir string) bool {
	at := ""
	for seg := range strings.SplitSeq(dir, "/") {
		if dir == "" {
			break
		}
		e, _ := t.entry(at, seg)
		at = path.Join(at, seg)
		if e == nil || !e.IsDir() && !agentworkspace.FollowsDir(t.fsys, at) {
			return false
		}
	}
	return true
}

// A nodePackage is what is read of a package.json.
type nodePackage struct {
	test       string // the test script; "" when there is none, npm's placeholder counted so
	deps       bool   // it depends on something
	workspaces bool
	manager    string   // the packageManager field
	unrun      []string // scripts of the project's that an install would have run
	name       string
	needs      []string // the names it depends on
	entries    []entry
	// build and pretest say it has a script of the name.
	build, pretest bool
}

// npm init writes this; it is no test.
const npmPlaceholder = `echo "Error: no test specified" && exit 1`

// readPackage reads a directory's package.json. Its keys are matched as
// written: npm does.
func (t *nodeTree) readPackage(dir string) (nodePackage, error) {
	var p nodePackage
	if !t.isFile(dir, "package.json") {
		return p, errors.New("it is not a file of the tree")
	}
	src, err := readBounded(t.fsys, path.Join(dir, "package.json"))
	if err != nil {
		return p, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimPrefix(src, []byte("\ufeff")), &top); err != nil {
		return p, errors.New("it is not a JSON object")
	}
	var scripts map[string]any
	_ = json.Unmarshal(top["scripts"], &scripts) // another shape is no scripts
	if s, _ := scripts["test"].(string); strings.TrimSpace(s) != npmPlaceholder {
		p.test = strings.TrimSpace(s)
	}
	_, p.build = scripts["build"].(string)
	_, p.pretest = scripts["pretest"].(string)
	p.entries = entries(top)
	_ = json.Unmarshal(top["name"], &p.name)
	for _, key := range []string{"dependencies", "devDependencies", "peerDependencies"} {
		var deps map[string]any
		if json.Unmarshal(top[key], &deps) == nil {
			p.needs = append(p.needs, slices.Sorted(maps.Keys(deps))...)
		}
	}
	for _, name := range []string{"prepare", "postinstall"} {
		if _, ok := scripts[name].(string); ok {
			p.unrun = append(p.unrun, name)
		}
	}
	for _, key := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
		var deps map[string]any
		if json.Unmarshal(top[key], &deps) == nil && len(deps) > 0 {
			p.deps = true
		}
	}
	p.workspaces = len(top["workspaces"]) > 0 && string(top["workspaces"]) != "null"
	_ = json.Unmarshal(top["packageManager"], &p.manager)
	return p, nil
}

// A nodeMember is a workspace member of a project: its directory in the tree
// and relative to the project.
type nodeMember struct {
	dir, rel string
	pkg      nodePackage
}

// A nodeProject is one project with its packages.
type nodeProject struct {
	dir      string
	root     nodePackage
	lockfile string // "" when it has none that is known
	lock     nodeLock
	// unlocked says that it has no lockfile of any package manager and names
	// none but npm, which installs without one.
	unlocked bool
	// outsideWorkspace says that it is no pnpm workspace itself and lies
	// under one.
	outsideWorkspace bool
	members          []nodeMember
	notes, unproven  sayings
}

func (p *nodeProject) pnpm() bool { return p.lockfile == "pnpm-lock.yaml" }

// note and doubt say a thing of the project; a directory the message names is
// written into it.
func (p *nodeProject) note(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	p.notes.say(p.dir, message, message)
}

func (p *nodeProject) doubt(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	p.unproven.say(p.dir, message, message)
}

// dirName is a directory as it is shown: its name is project text.
func dirName(dir string) string {
	if dir == "" {
		return "the root"
	}
	return fmt.Sprintf("%q", dir)
}

// load reads a project: its package.json, its lockfile and its members.
func (t *nodeTree) load(dir string) (*nodeProject, error) {
	root, err := t.readPackage(dir)
	if err != nil {
		return nil, fmt.Errorf("its package.json cannot be read: %v", err)
	}
	p := &nodeProject{dir: dir, root: root, lock: newNodeLock()}
	p.lockfile = t.chooseLockfile(p)
	p.outsideWorkspace = t.underWorkspace(dir)
	if p.lockfile != "" {
		lock, err := t.readLock(path.Join(dir, p.lockfile))
		if err != nil {
			p.doubt("%s cannot be read, so the workspace's members are not known: %v", p.lockfile, err)
			return p, nil
		}
		p.lock = lock
	}
	manager, _, _ := strings.Cut(root.manager, "@")
	p.unlocked = !t.hasOwnLock(dir) && !t.isFile(dir, "pnpm-workspace.yaml") && !p.outsideWorkspace && !t.isFile(dir, ".yarnrc.yml") &&
		(manager == "" || manager == "npm")
	if p.unlocked {
		for _, r := range nodeRunners {
			if slices.Contains(root.needs, r) {
				p.lock.install("", r, "")
			}
		}
		if root.workspaces {
			p.doubt("the workspace's members are not known, since it has no lockfile")
		}
		if root.deps {
			p.doubt("it has no lockfile, so its tests run with whichever versions the place's package cache holds")
		}
	}
	t.members(p)
	return p, nil
}

// underWorkspace says whether a directory without a pnpm-workspace.yaml has
// one above it.
func (t *nodeTree) underWorkspace(dir string) bool {
	const name = "pnpm-workspace.yaml"
	return !t.isFile(dir, name) && slices.ContainsFunc(upTo(dir, "")[1:], func(d string) bool { return t.isFile(d, name) })
}

// chooseLockfile is the one the project installs from: that of the package
// manager package.json names, else the first there is.
func (t *nodeTree) chooseLockfile(p *nodeProject) string {
	var there []string
	for _, name := range nodeLockfiles {
		if t.isFile(p.dir, name) {
			there = append(there, name)
		}
	}
	manager, _, _ := strings.Cut(p.root.manager, "@")
	switch manager {
	case "pnpm":
		there = slices.DeleteFunc(there, func(n string) bool { return n != "pnpm-lock.yaml" })
	case "npm":
		there = slices.DeleteFunc(there, func(n string) bool { return n == "pnpm-lock.yaml" })
	case "yarn", "bun":
		return ""
	}
	if len(there) == 0 {
		return ""
	}
	if pnpm := there[0] == "pnpm-lock.yaml"; pnpm && len(there) > 1 {
		p.note("it has lockfiles of both pnpm and npm: pnpm's is used")
	}
	return there[0]
}

func (t *nodeTree) readLock(name string) (nodeLock, error) {
	f, err := t.fsys.Open(name)
	if err != nil {
		return nodeLock{}, errors.New("it cannot be opened")
	}
	defer f.Close()
	src, err := io.ReadAll(io.LimitReader(f, maxLockBytes+1))
	switch {
	case err != nil:
		return nodeLock{}, errors.New("it cannot be read")
	case len(src) > maxLockBytes:
		return nodeLock{}, fmt.Errorf("it is over %d bytes", maxLockBytes)
	}
	if strings.HasSuffix(name, ".yaml") {
		return readPnpmLock(src)
	}
	return readNpmLock(src)
}

// memberName says whether a directory a lockfile names can be taken: a plain
// path inside the project that a plan's patterns can name.
func memberName(rel string) bool {
	if rel == "" || len(rel) > maxMemberPattern || strings.Count(rel, "/") >= maxMemberDepth ||
		path.IsAbs(rel) || path.Clean(rel) != rel || rel == "." || strings.ContainsFunc(rel, unicode.IsControl) {
		return false
	}
	if segs := strings.Split(rel, "/"); slices.Contains(segs, "..") || slices.Contains(segs, "node_modules") {
		return false
	}
	rp, err := agentworkspace.ParseRestore(rel + "/package.json")
	if err != nil {
		return false
	}
	_, anchored := rp.Anchor()
	return anchored
}

// members reads the package.json of each member the lockfile names.
func (t *nodeTree) members(p *nodeProject) {
	for _, rel := range p.lock.members {
		switch {
		case len(p.members) >= maxNodeMembers:
			p.doubt("the workspace has more than %d members, and the rest are not looked at", maxNodeMembers)
			return
		case !memberName(rel):
			p.notes.say(rel, "the lockfile's member "+place+" is left out: it is not a directory of the project that can be named",
				place+" the lockfile names are left out: they are not directories of the project that can be named")
			continue
		}
		dir := path.Join(p.dir, rel)
		if !t.isDir(dir) || !t.isFile(dir, "package.json") {
			p.notes.say(rel, "the lockfile's member "+place+" has no package.json in the tree", place+" the lockfile names have no package.json in the tree")
			continue
		}
		pkg, err := t.readPackage(dir)
		if err != nil {
			p.unproven.say(dir, "the package.json of "+place+" cannot be read: "+err.Error(), "the package.json of "+place+" cannot be read: "+err.Error())
			continue
		}
		p.members = append(p.members, nodeMember{dir: dir, rel: rel, pkg: pkg})
	}
}

// A nodeFound is what the search of a tree for Node projects found.
type nodeFound struct {
	projects []*nodeProject
	packages []string    // every directory with a package.json
	skipped  [][2]string // directory and why it gets no check
}

// hasOwnLock says whether a directory has a lockfile of its own.
func (t *nodeTree) hasOwnLock(dir string) bool {
	return slices.ContainsFunc(slices.Concat(nodeLockfiles, otherLockfiles), func(name string) bool { return t.isFile(dir, name) })
}

// findNode finds the projects of a tree. marked are the directories the walk
// took for TypeScript's, among them some with a tsconfig.json alone.
func findNode(ctx context.Context, t *nodeTree, marked []string, opts walk.Options) (nodeFound, walk.Report, error) {
	var found nodeFound
	hits, rep, err := walk.Files(ctx, t.fsys, "package.json", opts)
	if err != nil {
		return found, rep, err
	}
	has := map[string]bool{}
	for _, h := range hits {
		dir := path.Dir(h.Path)
		if dir == "." {
			dir = ""
		}
		has[dir] = true
		found.packages = append(found.packages, dir)
	}
	// Parents first, so that a project claims its members before they are
	// looked at.
	slices.Sort(found.packages)
	claimed := map[string]bool{}
	for _, dir := range found.packages {
		if err := ctx.Err(); err != nil {
			return found, rep, err
		}
		above := slices.ContainsFunc(upTo(dir, "")[1:], func(d string) bool { return has[d] })
		if claimed[dir] || above && !t.hasOwnLock(dir) {
			continue
		}
		if len(found.projects) >= maxNodeProjects {
			found.skipped = append(found.skipped, [2]string{dir, fmt.Sprintf("more than %d projects were found", maxNodeProjects)})
			break
		}
		p, err := t.load(dir)
		if err != nil {
			found.skipped = append(found.skipped, [2]string{dir, err.Error()})
			continue
		}
		for _, m := range p.members {
			claimed[m.dir] = true
		}
		found.projects = append(found.projects, p)
	}
	for _, dir := range marked {
		if !slices.ContainsFunc(found.packages, func(d string) bool { return within(d, dir) || within(dir, d) }) {
			found.skipped = append(found.skipped, [2]string{dir, "it has no package.json"})
		}
	}
	return found, rep, nil
}

// unfound says whether below dir, where the search stopped, there is a
// package.json it did not come to, or more than can be told.
func (t *nodeTree) unfound(dir string, cut, packages []string) bool {
	for _, c := range cut {
		if !within(c, dir) {
			continue
		}
		below := t.directories(c)
		if len(below) >= maxScanDirs {
			return true
		}
		for _, d := range below {
			if t.isFile(d, "package.json") && !slices.Contains(packages, d) {
				return true
			}
		}
	}
	return false
}

// within says whether d is dir or below it.
func within(d, dir string) bool {
	return dir == "" || d == dir || strings.HasPrefix(d, dir+"/")
}
