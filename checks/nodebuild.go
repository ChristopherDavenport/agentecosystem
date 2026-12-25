package checks

import (
	"bytes"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
)

// What has to be built before a workspace's tests run. Members import each
// other by name, through the entries their package.json names, and those are
// often what a build writes: the tree holds none of it, or holds what was
// built from older source.

const (
	maxEntryDepth = 8
	maxEntries    = 200
)

// An entry is a file of a package that an import of it may come to.
type entry struct {
	path string
	// loose says it may be written without its extension, as "main" may.
	loose bool
}

// entryConditions are the conditions of "exports" that node or vite take;
// "types" and a condition of a project's own are not among them.
var entryConditions = []string{"browser", "default", "development", "import", "module", "node", "node-addons", "production", "require"}

// entries reads what a package.json says an import of the package gets. Where
// it has "exports", that is all there is to node and to vite; else "main" and
// "module".
func entries(top map[string]json.RawMessage) []entry {
	var out []entry
	if raw := top["exports"]; raw != nil && string(bytes.TrimSpace(raw)) != "null" {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			exportTargets(v, 0, &out)
		}
		return out
	}
	for _, key := range []string{"main", "module"} {
		var s string
		if json.Unmarshal(top[key], &s) == nil && s != "" {
			out = append(out, entry{s, true})
		}
	}
	return out
}

func exportTargets(v any, depth int, out *[]entry) {
	if depth > maxEntryDepth || len(*out) >= maxEntries {
		return
	}
	switch v := v.(type) {
	case string:
		typed := slices.ContainsFunc([]string{".d.ts", ".d.mts", ".d.cts"}, func(s string) bool { return strings.HasSuffix(v, s) })
		if strings.HasPrefix(v, "./") && !typed {
			*out = append(*out, entry{path: v})
		}
	case []any:
		for _, e := range v {
			exportTargets(e, depth+1, out)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if strings.HasPrefix(key, ".") || slices.Contains(entryConditions, key) {
				exportTargets(v[key], depth+1, out)
			}
		}
	}
}

// outputDirs are where builds write by custom.
var outputDirs = []string{"build", "dist", "lib", "out"}

// state says whether a member's entry is not in the tree, or is there as what
// an earlier build wrote: in a directory builds write to, and ignored by git.
func (t *nodeTree) state(top, dir string, e entry) (missing, stale bool) {
	name, ok := treePath(dir, e.path)
	if !ok || !within(name, dir) || name == dir {
		return false, false
	}
	// A pattern names what is under its fixed part.
	pattern := strings.Contains(e.path, "*")
	var found bool
	if pattern {
		segs := strings.Split(name, "/")
		n := slices.IndexFunc(segs, func(s string) bool { return strings.Contains(s, "*") })
		name = path.Join(segs[:n]...)
		found = t.isDir(name)
	} else {
		found = t.isPath(name)
		if !found && e.loose {
			for _, ending := range []string{".js", ".json", ".node", "/index.js"} {
				if t.isPath(name + ending) {
					name, found = name+ending, true
					break
				}
			}
		}
	}
	if !found {
		return true, false
	}
	rel, _ := relative(dir, name)
	dirs := strings.Split(rel, "/")
	if !pattern {
		dirs = dirs[:len(dirs)-1]
	}
	output := slices.ContainsFunc(dirs, func(d string) bool { return slices.Contains(outputDirs, d) })
	return false, output && t.ignored(top, name)
}

// isPath says whether the tree holds a file at a path.
func (t *nodeTree) isPath(name string) bool {
	dir, base := path.Split(name)
	dir = strings.TrimSuffix(dir, "/")
	return t.isDir(dir) && t.isFile(dir, base)
}

// memberOrder sorts a workspace's members so that each comes after those it
// depends on. Members that depend on each other come together, by name; they
// are Tarjan's components, which it finds in that order.
func memberOrder(members []nodeMember, needs [][]int) [][]int {
	index := make([]int, len(members))
	low := make([]int, len(members))
	on := make([]bool, len(members))
	var stack []int
	var out [][]int
	n := 0
	var visit func(v int)
	visit = func(v int) {
		n++
		index[v], low[v], on[v] = n, n, true
		stack = append(stack, v)
		for _, w := range needs[v] {
			switch {
			case index[w] == 0:
				visit(w)
				low[v] = min(low[v], low[w])
			case on[w]:
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] != index[v] {
			return
		}
		at := slices.Index(stack, v)
		component := slices.Clone(stack[at:])
		stack = stack[:at]
		for _, w := range component {
			on[w] = false
		}
		slices.SortFunc(component, func(a, b int) int { return strings.Compare(members[a].pkg.name, members[b].pkg.name) })
		out = append(out, component)
	}
	for v := range members {
		if index[v] == 0 {
			visit(v)
		}
	}
	return out
}

// dependencies gives for each member the members it names among its
// dependencies.
func (p *nodeProject) dependencies() (needs [][]int, byName map[string]int) {
	byName = map[string]int{}
	for i, m := range p.members {
		if _, taken := byName[m.pkg.name]; !taken && m.pkg.name != "" {
			byName[m.pkg.name] = i
		}
	}
	needs = make([][]int, len(p.members))
	for i, m := range p.members {
		for _, name := range m.pkg.needs {
			if j, ok := byName[name]; ok && j != i {
				needs[i] = append(needs[i], j)
			}
		}
	}
	return needs, byName
}

// imported says which members the commands' tests import: what a tested member
// depends on, directly or through others, and for a root that is run itself
// every member.
func (p *nodeProject) imported(r nodeRuns, needs [][]int) []bool {
	out := make([]bool, len(p.members))
	all := r.fallback || slices.ContainsFunc(r.runs, func(run *nodeRun) bool { return run.dir == p.dir })
	var take func(i int)
	take = func(i int) {
		if !out[i] {
			out[i] = true
			for _, j := range needs[i] {
				take(j)
			}
		}
	}
	for i, m := range p.members {
		switch {
		case all:
			take(i)
		case slices.ContainsFunc(r.runs, func(run *nodeRun) bool { return run.dir == m.dir }):
			for _, j := range needs[i] {
				take(j)
			}
		}
	}
	return out
}

// script is the command that runs a package's script.
func (p *nodeProject) script(dir, name string) agentworkspace.PlanCommand {
	if p.pnpm() {
		return cmd(dir, pnpm("run", name)...)
	}
	return cmd(dir, "npm", "run", name)
}

// memberBuilds builds the members the tests import that are not built from
// the source the run has, those depended on first.
func (p *nodeProject) memberBuilds(t *nodeTree, r nodeRuns) []agentworkspace.PlanCommand {
	needs, _ := p.dependencies()
	wanted := p.imported(r, needs)
	top, _ := repoTop(t.fsys, p.dir) // "" where none is seen
	var out []agentworkspace.PlanCommand
	for _, component := range memberOrder(p.members, needs) {
		var built []nodeMember
		for _, i := range component {
			if !wanted[i] {
				continue
			}
			m := p.members[i]
			unbuilt, gone := false, ""
			for _, e := range m.pkg.entries {
				missing, stale := t.state(top, m.dir, e)
				unbuilt = unbuilt || missing || stale
				if missing && gone == "" {
					gone = e.path
				}
			}
			switch {
			case unbuilt && m.pkg.build:
				built = append(built, m)
			case gone != "":
				p.note("the entry %q of %s is not in the tree, and it has no build script to make it", gone, dirName(m.dir))
			}
		}
		if len(component) > 1 && len(built) > 1 {
			p.note("%s and the others that depend on each other with it are built in the order of their names", dirName(built[0].dir))
		}
		for _, m := range built {
			out = append(out, p.script(m.dir, "build"))
		}
	}
	return out
}

// builds are the commands of a plan's build step: the members that have to be
// built, or the root's pretest in their place, which is the person's own way;
// then the pretest of each package whose script is run, which npm and pnpm
// run before a test. The fallback's npm test runs its own pretest.
func (p *nodeProject) builds(t *nodeTree, r nodeRuns) []agentworkspace.PlanCommand {
	own := p.root.pretest && p.root.test != ""
	var out []agentworkspace.PlanCommand
	if !own {
		out = p.memberBuilds(t, r)
	}
	if r.fallback {
		return out
	}
	if own {
		out = append(out, p.script(p.dir, "pretest"))
	}
	for _, run := range r.runs {
		if i := slices.IndexFunc(p.members, func(m nodeMember) bool { return m.dir == run.dir }); i >= 0 && p.members[i].pkg.pretest {
			out = append(out, p.script(run.dir, "pretest"))
		}
	}
	return out
}
