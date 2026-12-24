package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// tsserver searches the projects it has loaded and no other. A project is
// loaded when a file of it is opened, and a project with no config file
// holds the open files and what they import. So before references, a rename
// or a search of the workspace's symbols, the projects under the pair's
// directory are loaded, up to a bound:
//
//   - each tsconfig.json and jsconfig.json, which tsserver reads itself;
//   - each config one of those references, and each tsconfig*.json and
//     jsconfig*.json beside one. tsserver cannot be asked to load a file of
//     another name, so the sources it names that no project lists are held
//     in a project given its path aliases, for that one search;
//   - and the sources left over, for that one search, in one more.

const (
	// maxTSProjects bounds the projects loaded for a search: each may cost
	// tsserver tens of megabytes, and it dies when its heap is full.
	maxTSProjects = 30
	// maxTSProgramFiles ends the loading too, for projects so large that
	// fewer fill the heap: the files of the projects loaded, one counted
	// for each project that holds it.
	maxTSProgramFiles = 20000
	// maxTSConfigs bounds the config files read.
	maxTSConfigs = 200
	// maxTSEntries bounds the directory entries read to list a project
	// that git cannot list.
	maxTSEntries = 200000
	// The suffixes of the names tsserver is given for the projects it is
	// told to hold. No file of these names is written.
	tsHeldSuffix  = ".agentecosystem"
	tsFilesSuffix = ".agentecosystem-files"
	tsLooseName   = ".agentecosystem-loose"
)

var tsSourceExts = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// tsListing is what a pair's directory holds, by names relative to the
// workspace root.
type tsListing struct {
	configs  []string // tsconfig.json and jsconfig.json
	others   []string // other files named as configs are
	packages []string // package.json
	sources  []string
	left     []string // the names of build output directories left out
	cut      bool     // there is more than was listed
}

// key names a listing: the projects are loaded again when it changes.
func (l tsListing) key() string {
	var b strings.Builder
	for _, list := range [][]string{l.configs, l.others, l.packages, l.sources} {
		b.WriteString(strings.Join(list, "\x00"))
		b.WriteString("\x00\x00")
	}
	return b.String()
}

// tsBuildDir names the directory of build output a file is in, and is empty
// for one that is in none. git's listing leaves out what it ignores, so
// only a listing without it leaves out more than dist.
func tsBuildDir(rel string, git bool) string {
	parts := strings.Split(rel, "/")
	for _, p := range parts[:len(parts)-1] {
		switch p {
		case "dist":
			return p
		case "build", "out", "coverage":
			if !git {
				return p
			}
		}
	}
	return ""
}

// tsForeign says whether a file is installed or hidden: not one of the
// project's own.
func tsForeign(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts[:len(parts)-1] {
		if p == "node_modules" || p == "bower_components" || p == "jspm_packages" || strings.HasPrefix(p, ".") {
			return true
		}
	}
	return false
}

// tsSkipped says whether a file is left out of a listing.
func tsSkipped(rel string, git bool) bool {
	return tsForeign(rel) || tsBuildDir(rel, git) != ""
}

// tsCompiled says whether a source is the output of another beside it, as
// a.js of a.ts: searching both would find, and rename, everything twice.
func tsCompiled(rel string, have map[string]bool) bool {
	stem, ext := strings.TrimSuffix(rel, path.Ext(rel)), path.Ext(rel)
	switch ext {
	case ".js", ".jsx":
		return have[stem+".ts"] || have[stem+".tsx"]
	case ".mjs":
		return have[stem+".mts"]
	case ".cjs":
		return have[stem+".cts"]
	}
	if s, ok := strings.CutSuffix(rel, ".d.ts"); ok {
		return have[s+".ts"] || have[s+".tsx"]
	}
	return false
}

// tsNames sorts the names of a pair's directory, relative to it, into a
// listing.
func (s *server) tsNames(names []string, git bool) tsListing {
	var l tsListing
	var sources []string
	for _, n := range names {
		if tsForeign(n) {
			continue
		}
		rel := path.Join(s.pair.Dir, n)
		base := path.Base(n)
		source := slices.Contains(tsSourceExts, path.Ext(base)) && !strings.HasSuffix(base, ".min.js")
		if dir := tsBuildDir(n, git); dir != "" {
			if source {
				l.left = append(l.left, dir)
			}
			continue
		}
		switch {
		case base == "tsconfig.json" || base == "jsconfig.json":
			l.configs = append(l.configs, rel)
		case tsConfigName(base):
			l.others = append(l.others, rel)
		case base == "package.json":
			l.packages = append(l.packages, rel)
		case source:
			sources = append(sources, rel)
		}
	}
	have := make(map[string]bool, len(sources))
	for _, n := range sources {
		have[n] = true
	}
	sources = slices.DeleteFunc(sources, func(n string) bool { return tsCompiled(n, have) })
	for _, list := range []*[]string{&l.configs, &l.others, &l.packages, &sources, &l.left} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	l.sources = sources
	if limit := s.m.opts.MaxSyncFiles; len(l.sources) > limit {
		l.sources, l.cut = l.sources[:limit], true
	}
	return l
}

// tsFiles lists a pair's directory: what git has and does not ignore, or,
// where git cannot say, what a walk of the place finds.
func (s *server) tsFiles(ctx context.Context) (tsListing, error) {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	out, code, ok := s.git(bctx, "ls-files", "-z", "-c", "-o", "--exclude-standard")
	if ok && code == 0 {
		// git names a deleted file until the deletion is committed.
		if gone, code, ok := s.git(bctx, "ls-files", "-z", "-d"); ok && code == 0 {
			deleted := map[string]bool{}
			for _, n := range splitNUL(gone) {
				deleted[n] = true
			}
			return s.tsNames(slices.DeleteFunc(splitNUL(out), func(n string) bool { return deleted[n] }), true), nil
		}
		return s.tsNames(splitNUL(out), true), nil
	}
	base := s.pair.Dir
	if base == "" {
		base = "."
	}
	var names, left []string
	entries, cut := 0, false
	err := fs.WalkDir(s.m.ws.FS(), base, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			cut = true // what cannot be read is not searched
			return nil
		}
		if entries++; entries > maxTSEntries {
			cut = true
			return fs.SkipAll
		}
		name := p
		if base != "." {
			name = strings.TrimPrefix(p, base+"/")
		}
		if d.IsDir() {
			if p != base && tsSkipped(name+"/x", false) {
				// A directory of build output is not walked; that it
				// holds something is noted.
				if dir := tsBuildDir(name+"/x", false); dir != "" && s.holdsSource(p) {
					left = append(left, dir)
				}
				return fs.SkipDir
			}
			return nil
		}
		names = append(names, name)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return tsListing{}, err
	}
	l := s.tsNames(names, false)
	l.cut = l.cut || cut
	slices.Sort(left)
	l.left = slices.Compact(left)
	return l, nil
}

// holdsSource says whether a directory holds a source or a directory, which
// may.
func (s *server) holdsSource(dir string) bool {
	entries, err := fs.ReadDir(s.m.ws.FS(), dir)
	return err != nil || slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		return e.IsDir() || slices.Contains(tsSourceExts, path.Ext(e.Name()))
	})
}

// tsLooseOptions are the compiler options of the project of loose files:
// those that resolve the most.
var tsLooseOptions = map[string]any{
	"allowJs":                    true,
	"checkJs":                    false,
	"jsx":                        "preserve",
	"module":                     "esnext",
	"moduleResolution":           "bundler",
	"target":                     "esnext",
	"noEmit":                     true,
	"allowImportingTsExtensions": true,
	"resolveJsonModule":          true,
}

func (s *server) tsOpenProject(ctx context.Context, sess session, name string, files []string, options map[string]any) error {
	roots := make([]map[string]any, len(files))
	for i, f := range files {
		roots[i] = map[string]any{"fileName": s.absPath(f)}
	}
	return tsRequest(ctx, sess.conn, "openExternalProject", map[string]any{
		"projectFileName": name,
		"rootFiles":       roots,
		"options":         options,
	}, nil)
}

func (s *server) tsCloseProject(ctx context.Context, sess session, name string) error {
	return tsRequest(ctx, sess.conn, "closeExternalProject", map[string]any{"projectFileName": name}, nil)
}

// tsConfigFile reads a config file, once until something is reloaded.
func (s *server) tsConfigOf(t *tsState, rel string) *tsConfigFile {
	c := t.configs[rel]
	if c == nil {
		c = s.readConfig(rel)
		if t.configs == nil {
			t.configs = map[string]*tsConfigFile{}
		}
		t.configs[rel] = c
	}
	return c
}

// tsPackage reads a package.json, once until something is reloaded.
func (s *server) tsPackage(t *tsState, rel string) tsPackage {
	p, ok := t.packages[rel]
	if !ok {
		p, _ = s.readPackage(rel)
		if t.packages == nil {
			t.packages = map[string]tsPackage{}
		}
		t.packages[rel] = p
	}
	return p
}

func tsStandard(rel string) bool {
	base := path.Base(rel)
	return base == "tsconfig.json" || base == "jsconfig.json"
}

// under says whether a file is in dir or below it.
func under(file, dir string) bool {
	return dir == "." || strings.HasPrefix(file, dir+"/")
}

// A tsPlan is the configs of a listing that may be projects, in the order
// they are loaded, and what else there is to know of them.
type tsPlan struct {
	projects []*tsConfigFile
	all      []*tsConfigFile // those, and the ones that only name others
	cut      bool            // there are more configs than are read
}

// tsPlan reads the listing's configs and orders those that are projects:
// the ones above the asked file, nearest first; those that depend on it, by
// a reference or a package's dependencies; those already loaded; and the
// rest, nearest first. file is empty for a question about no file.
func (s *server) tsPlan(t *tsState, l tsListing, file string) tsPlan {
	var plan tsPlan
	seen, referenced, extended := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var read func(rel string)
	read = func(rel string) {
		if seen[rel] {
			return
		}
		if len(plan.all) >= maxTSConfigs {
			plan.cut = true
			return
		}
		seen[rel] = true
		c := s.tsConfigOf(t, rel)
		plan.all = append(plan.all, c)
		for _, e := range c.extended {
			extended[e] = true
		}
		for _, r := range c.refs {
			referenced[r] = true
			read(r)
		}
	}
	dirs := map[string]bool{}
	for _, rel := range l.configs {
		dirs[path.Dir(rel)] = true
	}
	// Those above the asked file are read first, to be within the bound.
	for _, rel := range l.configs {
		if file != "" && under(file, path.Dir(rel)) {
			read(rel)
		}
	}
	for _, rel := range l.configs {
		read(rel)
	}
	for _, rel := range l.others {
		if dirs[path.Dir(rel)] {
			read(rel)
		}
	}
	for _, c := range plan.all {
		switch {
		case c.empty && c.problem == "":
			// It only names others.
		case tsStandard(c.rel) || referenced[c.rel]:
			plan.projects = append(plan.projects, c)
		case c.given && !extended[c.rel]:
			// Another, beside one: unless it is what others start from.
			plan.projects = append(plan.projects, c)
		}
	}
	dependent := s.tsDependents(t, l, plan.all, file)
	common := func(dir string) int {
		n := 0
		a, b := strings.Split(dir, "/"), strings.Split(path.Dir(file), "/")
		for n < len(a) && n < len(b) && a[n] == b[n] {
			n++
		}
		return n
	}
	depth := func(dir string) int {
		if dir == "." {
			return 0
		}
		return strings.Count(dir, "/") + 1
	}
	rank := func(c *tsConfigFile) (int, int) {
		dir := path.Dir(c.rel)
		switch {
		case file != "" && under(file, dir):
			return 0, -depth(dir)
		case dependent[c.rel]:
			return 1, depth(dir)
		case slices.Contains(t.held, c.rel):
			return 2, 0
		case file != "":
			return 3, -common(dir)
		}
		return 3, depth(dir)
	}
	slices.SortStableFunc(plan.projects, func(a, b *tsConfigFile) int {
		ar, ak := rank(a)
		br, bk := rank(b)
		if ar != br {
			return ar - br
		}
		if ak != bk {
			return ak - bk
		}
		if d := strings.Compare(path.Dir(a.rel), path.Dir(b.rel)); d != 0 {
			return d
		}
		if x, y := tsStandard(a.rel), tsStandard(b.rel); x != y {
			if x {
				return -1
			}
			return 1
		}
		return strings.Compare(a.rel, b.rel)
	})
	return plan
}

// tsDependents names the configs whose projects depend on the one of file:
// by a reference to a config above it, or because their package depends on
// its package.
func (s *server) tsDependents(t *tsState, l tsListing, configs []*tsConfigFile, file string) map[string]bool {
	out := map[string]bool{}
	if file == "" {
		return out
	}
	// The nearest directory above the file that has a config.
	own := ""
	for _, dir := range s.tsAbove(file) {
		if slices.ContainsFunc(configs, func(c *tsConfigFile) bool { return path.Dir(c.rel) == dir }) {
			own = dir
			break
		}
	}
	targets := map[string]bool{}
	for _, c := range configs {
		if own != "" && path.Dir(c.rel) == own {
			targets[c.rel] = true
		}
	}
	for again := true; again; {
		again = false
		for _, c := range configs {
			if !targets[c.rel] && slices.ContainsFunc(c.refs, func(r string) bool { return targets[r] }) {
				targets[c.rel], out[c.rel], again = true, true, true
			}
		}
	}
	packages := l.packages[:min(len(l.packages), maxTSConfigs)]
	// nearest is the directory of the package a directory is in.
	has := map[string]bool{}
	for _, rel := range packages {
		has[path.Dir(rel)] = true
	}
	nearest := func(dir string) string {
		for !has[dir] && dir != "." && dir != "/" {
			dir = path.Dir(dir)
		}
		return dir
	}
	mine := nearest(path.Dir(file))
	if !has[mine] {
		return out
	}
	names := map[string]bool{s.tsPackage(t, path.Join(mine, "package.json")).Name: true}
	delete(names, "")
	users := map[string]bool{}
	for again := true; again; {
		again = false
		for _, rel := range packages {
			dir := path.Dir(rel)
			if users[dir] || dir == mine {
				continue
			}
			p := s.tsPackage(t, rel)
			for name := range names {
				if p.Dependencies[name] != "" || p.DevDependencies[name] != "" {
					users[dir], again = true, true
					if p.Name != "" {
						names[p.Name] = true
					}
					break
				}
			}
		}
	}
	for _, c := range configs {
		if users[nearest(path.Dir(c.rel))] {
			out[c.rel] = true
		}
	}
	return out
}

// A tsProject is what a loaded project lists, and what is wrong with its
// config, asked for once until a source changes.
type tsProject struct {
	files []string // absolute
	bad   string
}

// tsAsk asks a loaded project what it holds and whether its config is sound.
func (s *server) tsAsk(ctx context.Context, sess session, rel string) (tsProject, error) {
	abs := s.absPath(rel)
	var info tsProjectInfo
	err := tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": abs, "projectFileName": abs, "needFileNameList": true}, &info)
	switch {
	case err != nil && !refused(err):
		return tsProject{}, err
	case err != nil:
		return tsProject{bad: "TypeScript could not load it"}, nil
	case info.LanguageServiceDisabled:
		return tsProject{files: info.FileNames, bad: "it holds too much JavaScript to search"}, nil
	}
	p := tsProject{files: info.FileNames}
	list, err := s.tsConfigDiagnostics(ctx, sess, abs)
	if err != nil && !refused(err) {
		return p, err
	}
	for _, d := range list {
		if !tsHarmless[d.Code] {
			p.bad = fmt.Sprintf("line %d: %s", d.Start.Line, gist(d.Text))
			break
		}
	}
	return p, nil
}

// tsHarmless are the errors of a config that change neither what its project
// holds nor where its imports lead: deprecated options, the layout of what
// it would build, the settings of projects that reference each other, and
// having no source.
var tsHarmless = map[int]bool{5101: true, 5107: true, 5011: true, 6306: true, 6310: true, 18002: true, 18003: true}

// A tsSearch is what is to be held for one search, and what it leaves out.
type tsSearch struct {
	held   []tsNamed // projects held for this search alone
	loose  []string
	missed []string
}

// tsNamed is a config tsserver cannot load, and the sources it names that no
// project lists.
type tsNamed struct {
	config *tsConfigFile
	files  []string
}

// tsLoad loads the plan's projects within the bounds, and says what is left
// for the search to hold and what it cannot. The caller holds the server's
// turn.
func (s *server) tsLoad(ctx context.Context, sess session, l tsListing, plan tsPlan, file string) (tsSearch, error) {
	var out tsSearch
	t := sess.ts
	// What is no longer wanted is let go before more is loaded.
	var wanted []string
	for _, c := range plan.projects {
		if tsStandard(c.rel) && len(wanted) < maxTSProjects {
			wanted = append(wanted, c.rel)
		}
	}
	letGo := func(rel string) error {
		if !slices.Contains(t.held, rel) {
			return nil
		}
		if err := s.tsCloseProject(ctx, sess, s.absPath(rel)+tsHeldSuffix); err != nil && !refused(err) {
			return err
		}
		t.held = slices.DeleteFunc(t.held, func(h string) bool { return h == rel })
		delete(t.info, rel)
		return nil
	}
	for _, rel := range slices.Clone(t.held) {
		if !slices.Contains(wanted, rel) {
			if err := letGo(rel); err != nil {
				return out, err
			}
		}
	}
	// Half the query's time is for loading, the rest for the search.
	lctx, cancel := s.m.withBound(ctx, s.m.opts.QueryTimeout/2)
	defer cancel()
	covered, held := map[string]bool{}, map[string]bool{}
	skippedDirs, skippedFiles := map[string]bool{}, map[string]bool{}
	loaded, programFiles, skipped := 0, 0, 0
	why := ""
	full := func(free bool) bool {
		switch {
		case loaded >= maxTSProjects:
			why = fmt.Sprintf("at most %d are loaded", maxTSProjects)
		case programFiles >= maxTSProgramFiles:
			why = fmt.Sprintf("those loaded hold %d files, and more would not fit in memory", programFiles)
		case !free && lctx.Err() != nil && loaded > 0:
			why = "loading them took half the query's time"
		default:
			return false
		}
		return true
	}
	var bad []string
	for _, c := range plan.all {
		if c.empty && c.problem != "" {
			bad = append(bad, c.rel+" ("+c.problem+")")
		}
	}
	for _, c := range plan.projects {
		if tsStandard(c.rel) {
			isHeld := slices.Contains(t.held, c.rel)
			if full(isHeld) {
				// One held from before must not stay beyond the bound.
				if err := letGo(c.rel); err != nil {
					return out, err
				}
				skipped++
				skippedDirs[path.Dir(c.rel)] = true
				continue
			}
			if !isHeld {
				abs := s.absPath(c.rel)
				err := s.tsOpenProject(ctx, sess, abs+tsHeldSuffix, []string{c.rel}, map[string]any{})
				if err != nil && !refused(err) {
					return out, err
				}
				t.held = append(t.held, c.rel)
			}
			p, ok := t.info[c.rel]
			if !ok {
				var err error
				if p, err = s.tsAsk(ctx, sess, c.rel); err != nil {
					return out, err
				}
				if t.info == nil {
					t.info = map[string]tsProject{}
				}
				t.info[c.rel] = p
			}
			loaded++
			programFiles += len(p.files)
			for _, f := range p.files {
				covered[f] = true
			}
			switch {
			case p.bad != "":
				bad = append(bad, c.rel+" ("+p.bad+")")
			case c.problem != "":
				bad = append(bad, c.rel+" ("+c.problem+")")
			}
			continue
		}
		var files []string
		for _, f := range l.sources {
			if !covered[s.absPath(f)] && !held[f] && c.holds(f) {
				files = append(files, f)
			}
		}
		if c.problem != "" {
			bad = append(bad, c.rel+" ("+c.problem+")")
		}
		if len(files) == 0 {
			continue
		}
		if full(false) {
			skipped++
			for _, f := range files {
				skippedFiles[f] = true
			}
			continue
		}
		loaded++
		programFiles += len(files)
		for _, f := range files {
			held[f] = true
		}
		out.held = append(out.held, tsNamed{c, files})
	}

	// The sources no project has, and the aliases they are read without.
	configDir := func(f string) (dir string, at []*tsConfigFile) {
		for _, d := range s.tsAbove(f) {
			for _, c := range plan.all {
				if path.Dir(c.rel) == d {
					at = append(at, c)
				}
			}
			if len(at) > 0 {
				return d, at
			}
		}
		return "", nil
	}
	aliased, alias := 0, ""
	for _, f := range l.sources {
		if covered[s.absPath(f)] || held[f] || skippedFiles[f] {
			continue
		}
		dir, at := configDir(f)
		if skippedDirs[dir] {
			continue
		}
		out.loose = append(out.loose, f)
		for _, c := range at {
			if len(c.paths) > 0 || c.baseURL != nil {
				aliased, alias = aliased+1, c.rel
				break
			}
		}
	}

	if skipped > 0 {
		near := "the workspace root"
		if file != "" {
			near = file
		}
		out.missed = append(out.missed, fmt.Sprintf("%d of %d projects were not searched (%s, those nearest %s first)", skipped, loaded+skipped, why, near))
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		bad = slices.Compact(bad)
		more := ""
		if len(bad) > 3 {
			bad, more = bad[:3], fmt.Sprintf(" and %d more", len(bad)-3)
		}
		out.missed = append(out.missed, "TypeScript cannot read all of "+gist(strings.Join(bad, ", "))+more)
	}
	if aliased > 0 {
		out.missed = append(out.missed, fmt.Sprintf("%d files are in no project, so the path aliases of %s are not followed in them", aliased, alias))
	}
	if plan.cut || l.cut {
		out.missed = append(out.missed, "the project has more files than are read")
	}
	if len(l.left) > 0 {
		out.missed = append(out.missed, "what is in "+strings.Join(l.left, "/, ")+"/ directories is taken for build output and not searched")
	}
	return out, nil
}

// wholeProject readies a tsserver for a question about the whole project,
// asked at file or at none, and says on the answer when not all of it could
// be. done ends the projects held for this search alone, so that no other
// answer is given under their options; it must be called, also after an
// error. l is what was listed. The caller holds the server's turn.
func (q *asked) wholeProject(ctx context.Context, file string) (done func(), l tsListing, err error) {
	s, sess := q.s, q.sess
	done = func() {}
	if sess.ts == nil {
		return done, l, nil
	}
	t := sess.ts
	l, err = s.tsFiles(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return done, l, err
		}
		q.meta.Truncated = true
		q.meta.Message = beside(q.meta.Message, fmt.Sprintf("the project's files could not be listed (%v), so only the projects TypeScript has loaded were searched", err))
		return done, l, nil
	}
	// A file that is new to the list may not yet be in its project.
	if t.listed != "" && t.listed != l.key() {
		if err := s.tsReload(ctx, sess); err != nil {
			return done, l, err
		}
	}
	t.listed = l.key()
	search, err := s.tsLoad(ctx, sess, l, s.tsPlan(t, l, file), file)
	if err != nil {
		return done, l, err
	}

	var opened []string
	done = func() {
		// The query's bound may have passed; the projects are still closed.
		cctx, cancel := s.m.withBound(context.WithoutCancel(ctx), s.m.opts.SyncTimeout)
		defer cancel()
		for _, name := range opened {
			_ = s.tsCloseProject(cctx, sess, name)
		}
	}
	hold := func(name string, files []string, options map[string]any) error {
		opened = append(opened, name)
		var info tsProjectInfo
		err := s.tsOpenProject(ctx, sess, name, files, options)
		if err == nil {
			err = tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": s.absPath(files[0]), "projectFileName": name, "needFileNameList": false}, &info)
		}
		if err != nil && !refused(err) {
			return err
		}
		if info.LanguageServiceDisabled {
			search.missed = append(search.missed, fmt.Sprintf("%d files hold too much JavaScript to search", len(files)))
		}
		return nil
	}
	for _, h := range search.held {
		options := maps.Clone(tsLooseOptions)
		if len(h.config.paths) > 0 {
			paths := map[string][]string{}
			for alias, targets := range h.config.paths {
				for _, target := range targets {
					paths[alias] = append(paths[alias], s.absPath(target))
				}
			}
			options["paths"] = paths
		}
		if h.config.baseURL != nil {
			options["baseUrl"] = s.absPath(*h.config.baseURL)
		}
		if err := hold(s.absPath(h.config.rel)+tsFilesSuffix, h.files, options); err != nil {
			return done, l, err
		}
	}
	if len(search.loose) > 0 {
		if err := hold(s.absPath(path.Join(s.pair.Dir, tsLooseName)), search.loose, tsLooseOptions); err != nil {
			return done, l, err
		}
	}
	if len(search.missed) > 0 {
		q.meta.Truncated = true
		q.meta.Message = beside(q.meta.Message, "uses may be missing: "+strings.Join(search.missed, "; "))
	}
	return done, l, nil
}

// tsSymbolKinds are the protocol's kinds for tsserver's words.
var tsSymbolKinds = map[string]int{
	"module": 2, "class": 5, "local class": 5, "method": 6, "property": 7,
	"getter": 7, "setter": 7, "constructor": 9, "enum": 10, "interface": 11,
	"function": 12, "local function": 12, "var": 13, "let": 13,
	"local var": 13, "parameter": 13, "const": 14, "enum member": 22,
	"type": 11, "type parameter": 26,
}

// tsSymbols searches the symbols of every project, which workspace/symbol
// does not: it asks about the project of one open file, and fails with
// none open.
func (q *asked) tsSymbols(ctx context.Context, query string) ([]rawSymbol, error) {
	done, _, err := q.wholeProject(ctx, "")
	defer done()
	if err != nil {
		return nil, err
	}
	s := q.s
	// More than are kept, so that the project's own are not cut for those
	// of what it depends on.
	limit := 4 * s.m.opts.MaxLocations
	var items []struct {
		Name          string `json:"name"`
		Kind          string `json:"kind"`
		ContainerName string `json:"containerName"`
		File          string `json:"file"`
		Start         struct {
			Line   int `json:"line"`
			Offset int `json:"offset"`
		} `json:"start"`
	}
	if err := tsRequest(ctx, q.sess.conn, "navto", map[string]any{"searchValue": query, "maxResultCount": limit}, &items); err != nil {
		return nil, err
	}
	if len(items) >= limit {
		q.meta.Truncated = true
	}
	var own, others []rawSymbol
	for _, it := range items {
		if it.Kind == "alias" { // an import of a symbol, not one
			continue
		}
		at := rawPosition{Line: it.Start.Line - 1, Character: it.Start.Offset - 1}
		loc, err := json.Marshal(map[string]any{"uri": fileURI(it.File), "range": rawRange{Start: at, End: at}})
		if err != nil {
			return nil, err
		}
		r := rawSymbol{Name: it.Name, Kind: tsSymbolKinds[it.Kind], ContainerName: it.ContainerName, Location: loc}
		if rel, outside := placeFile(s.m.ws.Root(), it.File); !outside && !tsSkipped(rel, true) {
			own = append(own, r)
		} else {
			others = append(others, r)
		}
	}
	return append(own, others...), nil
}
