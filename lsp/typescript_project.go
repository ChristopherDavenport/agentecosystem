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
// directory are loaded, the nearest first and up to a bound:
//
//   - each tsconfig.json and jsconfig.json, which tsserver can be told to
//     hold;
//   - each config of another name that one references, by opening a file of
//     it: tsserver then finds and loads the project itself;
//   - and the sources left over, for that one search, in a project of their
//     own.

const (
	// maxTSProjects bounds the projects loaded for a search: each may cost
	// tsserver tens of megabytes, and it dies when its heap is full. Loading
	// ends too when it has taken half the query's time.
	maxTSProjects = 30
	// maxTSMisses is how many files of a directory are opened in search of a
	// referenced project before the directory is passed over.
	maxTSMisses = 2
	// maxTSConfigs bounds the config files read.
	maxTSConfigs = 200
	// maxTSEntries bounds the directory entries read to list or compare the
	// files of a place.
	maxTSEntries = 200000
	// maxTSNested bounds the repositories within the place that are listed.
	maxTSNested = 20
	// maxTSIgnored bounds the entries looked through for sources in what git
	// ignores.
	maxTSIgnored = 4000
	// The names tsserver is given for the projects it is told to hold. No
	// file of these names is written.
	tsHeldSuffix = ".agentecosystem"
	tsLooseName  = ".agentecosystem-loose"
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

// tsGitFiles names, relative to the pair's directory, what git has and does
// not ignore there, with the files of the submodules and other repositories
// within it. ok is false where git cannot say; cut when not every one of
// those could be listed.
func (s *server) tsGitFiles(ctx context.Context) (names []string, cut, ok bool) {
	lines := func(args ...string) ([]string, bool) {
		out, code, ok := s.git(ctx, args...)
		if !ok || code != 0 {
			return nil, false
		}
		return splitNUL(out), true
	}
	tracked, ok1 := lines("ls-files", "-z", "-s")
	untracked, ok2 := lines("ls-files", "-z", "-o", "--exclude-standard")
	deleted, ok3 := lines("ls-files", "-z", "-d")
	if !ok1 || !ok2 || !ok3 {
		return nil, false, false
	}
	var nested []string
	// git names a deleted file until the deletion is committed.
	gone := map[string]bool{}
	for _, n := range deleted {
		gone[n] = true
	}
	for _, line := range tracked {
		entry, name, _ := strings.Cut(line, "\t")
		switch {
		case strings.HasPrefix(entry, "160000 "): // a repository's commit
			nested = append(nested, name)
		case !gone[name]:
			names = append(names, name)
		}
	}
	add := func(dir string, listed []string) {
		for _, n := range listed {
			if within, isDir := strings.CutSuffix(n, "/"); isDir { // a repository git does not track
				nested = append(nested, path.Join(dir, within))
			} else {
				names = append(names, path.Join(dir, n))
			}
		}
	}
	add("", untracked)
	for i := 0; i < len(nested); i++ {
		if i == maxTSNested {
			return names, true, true
		}
		listed, ok := lines("-C", nested[i], "ls-files", "-z", "-c", "-o", "--exclude-standard")
		cut = cut || !ok
		add(nested[i], listed)
	}
	return names, cut, true
}

// tsFiles lists a pair's directory: what git has and does not ignore, or,
// where git cannot say, what a walk of the place finds.
func (s *server) tsFiles(ctx context.Context) (tsListing, error) {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	if listed, cut, ok := s.tsGitFiles(bctx); ok {
		l := s.tsNames(listed, true)
		l.cut = l.cut || cut
		return l, nil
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

// tsIgnored names the directories git ignores that hold sources no loaded
// project has, which are so not searched. Installed packages and the usual
// directories of build output are expected to be ignored.
func (s *server) tsIgnored(ctx context.Context, covered map[string]bool) []string {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	out, code, ok := s.git(bctx, "ls-files", "-z", "-o", "-i", "--exclude-standard", "--directory")
	if !ok || code != 0 {
		return nil
	}
	var found []string
	entries := 0
	for _, n := range splitNUL(out) {
		name, isDir := strings.CutSuffix(n, "/")
		base := path.Base(name)
		if !isDir || tsForeign(n+"x") || tsBuildDir(n+"x", false) != "" || base == "target" || base == "vendor" {
			continue
		}
		missed := false
		_ = fs.WalkDir(s.m.ws.FS(), path.Join(s.pair.Dir, name), func(p string, d fs.DirEntry, err error) error {
			switch entries++; {
			case err != nil || entries > maxTSIgnored:
				return fs.SkipAll
			case d.IsDir() && d.Name() == "node_modules":
				return fs.SkipDir
			case !d.IsDir() && slices.Contains(tsSourceExts, path.Ext(p)) && !covered[s.absPath(p)]:
				missed = true
				return fs.SkipAll
			}
			return nil
		})
		if missed {
			found = append(found, path.Join(s.pair.Dir, name)+"/")
		}
	}
	return found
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

// tsConfigOf reads a config file, once until something is reloaded.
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

func tsStandard(rel string) bool {
	base := path.Base(rel)
	return base == "tsconfig.json" || base == "jsconfig.json"
}

// under says whether a file is in dir or below it.
func under(file, dir string) bool {
	return dir == "." || strings.HasPrefix(file, dir+"/")
}

// tsNearest orders names by how near they are to file: by how many of its
// directories they share, then the shallower, then by name.
func tsNearest(file string) func(a, b string) int {
	of := strings.Split(path.Dir(file), "/")
	rank := func(name string) (shared, depth int) {
		dir := path.Dir(name)
		if dir == "." {
			return 0, 0
		}
		parts := strings.Split(dir, "/")
		for shared < len(of) && shared < len(parts) && of[shared] == parts[shared] {
			shared++
		}
		return shared, len(parts)
	}
	return func(a, b string) int {
		as, ad := rank(a)
		bs, bd := rank(b)
		switch {
		case as != bs:
			return bs - as
		case ad != bd:
			return ad - bd
		}
		return strings.Compare(a, b)
	}
}

// A tsPlan is the configs of a listing, nearest the asked file first.
type tsPlan struct {
	standard   []string // the tsconfig.json and jsconfig.json files
	referenced []string // the configs of other names that one references
	from       []string // the directories of the configs that reference those
	read       []string // every config read: those, and the ones of other names
	cut        bool     // there are more configs than are read
}

func (s *server) tsPlan(t *tsState, l tsListing, file string) tsPlan {
	var plan tsPlan
	read := func(rel string) bool {
		if slices.Contains(plan.read, rel) {
			return false
		}
		if len(plan.read) >= maxTSConfigs {
			plan.cut = true
			return false
		}
		plan.read = append(plan.read, rel)
		return true
	}
	plan.standard = slices.SortedFunc(slices.Values(l.configs), tsNearest(file))
	for _, rel := range plan.standard {
		read(rel)
	}
	for i := 0; i < len(plan.read); i++ {
		rel := plan.read[i]
		for _, ref := range s.tsConfigOf(t, rel).refs {
			if !tsStandard(ref) && read(ref) {
				plan.referenced = append(plan.referenced, ref)
				plan.from = append(plan.from, path.Dir(rel))
			}
		}
	}
	// A config of another name that nothing references is read for what it
	// says of aliases alone.
	for _, rel := range l.others {
		read(rel)
	}
	return plan
}

// A tsProject is what a loaded project lists, and what is wrong with its
// config, asked for once until a file changes.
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

// A tsSearch is one search of the whole project: what is held for it alone,
// and what it leaves out.
type tsSearch struct {
	opened  []string        // documents opened to load referenced projects
	covered map[string]bool // the files, absolute, of the loaded projects
	loose   []string        // the sources none of those lists
	missed  []string        // why not all of the project is searched
	aliases string          // what aliases may hide from it
}

// tsLoad loads the plan's projects within the bound, and says what is left
// for the search to hold and what it cannot. The caller holds the server's
// turn.
func (s *server) tsLoad(ctx context.Context, sess session, l tsListing, plan tsPlan, file string, out *tsSearch) error {
	t := sess.ts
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
	// What is no longer among the nearest is let go before more is loaded.
	for _, rel := range slices.Clone(t.held) {
		if !slices.Contains(plan.standard[:min(len(plan.standard), maxTSProjects)], rel) {
			if err := letGo(rel); err != nil {
				return err
			}
		}
	}
	// Half the query's time is for loading, the rest for the search.
	lctx, cancel := s.m.withBound(ctx, s.m.opts.QueryTimeout/2)
	defer cancel()
	loaded, skipped := 0, 0
	full := func() bool { return loaded >= maxTSProjects || loaded > 0 && lctx.Err() != nil }
	var bad []string
	note := func(rel, why string) {
		if why == "" {
			why = s.tsConfigOf(t, rel).problem
		}
		if why != "" {
			bad = append(bad, rel+" ("+why+")")
		}
	}
	skippedDirs := map[string]bool{}
	out.covered = map[string]bool{}
	// add counts a loaded project; one with no source, which only names
	// others, costs nothing.
	add := func(rel string, p tsProject) {
		source := false
		for _, f := range p.files {
			out.covered[f] = true
			source = source || slices.Contains(tsSourceExts, path.Ext(f))
		}
		if source {
			loaded++
		}
		note(rel, p.bad)
	}
	for _, rel := range plan.standard {
		held := slices.Contains(t.held, rel)
		// One held from before costs no time, but must not stay beyond the
		// number.
		if loaded >= maxTSProjects || !held && full() {
			if err := letGo(rel); err != nil {
				return err
			}
			skipped++
			skippedDirs[path.Dir(rel)] = true
			continue
		}
		if !held {
			err := s.tsOpenProject(ctx, sess, s.absPath(rel)+tsHeldSuffix, []string{rel}, map[string]any{})
			if err != nil && !refused(err) {
				return err
			}
			t.held = append(t.held, rel)
		}
		p, ok := t.info[rel]
		if !ok {
			var err error
			if p, err = s.tsAsk(ctx, sess, rel); err != nil {
				return err
			}
			if t.info == nil {
				t.info = map[string]tsProject{}
			}
			t.info[rel] = p
		}
		add(rel, p)
	}
	found, err := s.tsLoadReferenced(ctx, sess, l, plan, file, full, add, out)
	if err != nil {
		return err
	}

	// The sources no loaded project has. One that is open is in a project
	// already; holding it in another would take it from its own.
	open := map[string]bool{}
	for _, uri := range s.syncedDocs() {
		open[uri] = true
	}
	hidden, hiding := 0, ""
	for _, f := range l.sources {
		abs := s.absPath(f)
		if out.covered[abs] || open[fileURI(abs)] || skippedDirs[s.tsConfigDir(f, plan)] {
			continue
		}
		out.loose = append(out.loose, f)
		if c := s.tsAliasesAbove(t, f, plan, found); c != "" {
			hidden, hiding = hidden+1, c
		}
	}

	for _, rel := range plan.read {
		if !slices.Contains(plan.standard, rel) && !slices.Contains(found, rel) {
			note(rel, "") // one that was not loaded and cannot be read
		}
	}
	if skipped > 0 {
		near := "the workspace root"
		if file != "" {
			near = file
		}
		out.missed = append(out.missed, fmt.Sprintf("%d of %d projects were not searched (loading ends at %d, or after half the query's time; those nearest %s are loaded first)", skipped, loaded+skipped, maxTSProjects, near))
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
	if hidden > 0 {
		out.aliases = fmt.Sprintf("%d files are in no project and are searched without the path aliases of %s, so a use through an alias may be missing", hidden, hiding)
	}
	if plan.cut || l.cut {
		out.missed = append(out.missed, "the project has more files than are read")
	}
	if len(l.left) > 0 {
		out.missed = append(out.missed, "what is in "+strings.Join(l.left, "/, ")+"/ directories is taken for build output and not searched")
	}
	if ignored := s.tsIgnored(ctx, out.covered); len(ignored) > 0 {
		out.missed = append(out.missed, "files git ignores are not searched, as in "+gist(strings.Join(ignored, ", ")))
	}
	return nil
}

// tsLoadReferenced loads the referenced configs of other names. tsserver
// cannot be told to load one, so a source that no project has yet is opened
// and tsserver asked which project it put it in. It returns the configs so
// loaded; the sources of one not found are searched with the loose ones.
func (s *server) tsLoadReferenced(ctx context.Context, sess session, l tsListing, plan tsPlan, file string, full func() bool, add func(string, tsProject), out *tsSearch) (found []string, err error) {
	if len(plan.referenced) == 0 {
		return nil, nil
	}
	// take records the project tsserver has a document in, when it is one of
	// those looked for.
	take := func(rel string) (bool, error) {
		info, err := s.tsServes(ctx, sess, rel)
		if err != nil {
			if refused(err) {
				err = nil
			}
			return false, err
		}
		config, outside := placeFile(s.m.ws.Root(), info.ConfigFileName)
		if outside || !slices.Contains(plan.referenced, config) || slices.Contains(found, config) {
			return false, nil
		}
		p, err := s.tsAsk(ctx, sess, config)
		if err != nil {
			return false, err
		}
		found = append(found, config)
		add(config, p)
		return true, nil
	}
	for _, uri := range s.syncedDocs() { // what is open already
		if abs, ok := uriPath(uri); ok {
			if rel, outside := placeFile(s.m.ws.Root(), abs); !outside {
				if _, err := take(rel); err != nil {
					return found, err
				}
			}
		}
	}
	misses, tries := map[string]int{}, 0
	for _, f := range slices.SortedFunc(slices.Values(l.sources), tsNearest(file)) {
		if len(found) == len(plan.referenced) || full() || tries >= 2*maxTSProjects {
			break
		}
		dir, abs := path.Dir(f), s.absPath(f)
		if out.covered[abs] || misses[dir] >= maxTSMisses || !slices.ContainsFunc(plan.from, func(d string) bool { return under(f, d) }) {
			continue
		}
		uri := fileURI(abs)
		s.syncMu.Lock()
		_, open := s.docs[uri]
		var unread error
		if !open {
			unread = s.openDoc(ctx, sess, f)
		}
		s.syncMu.Unlock()
		if open || unread != nil {
			continue
		}
		tries++
		taken, err := take(f)
		if taken {
			out.opened = append(out.opened, uri)
			continue
		}
		misses[dir]++
		s.syncMu.Lock()
		s.closeDoc(ctx, sess, uri)
		s.syncMu.Unlock()
		if err != nil {
			return found, err
		}
	}
	return found, nil
}

// tsConfigDir is the nearest directory above a source that has a config.
func (s *server) tsConfigDir(file string, plan tsPlan) string {
	for _, dir := range s.tsAbove(file) {
		if slices.ContainsFunc(plan.read, func(c string) bool { return path.Dir(c) == dir }) {
			return dir
		}
	}
	return ""
}

// tsAliasesAbove names a config, of those nearest above a source, that gives
// path aliases and was not loaded as a referenced project.
func (s *server) tsAliasesAbove(t *tsState, file string, plan tsPlan, found []string) string {
	dir := s.tsConfigDir(file, plan)
	for _, c := range plan.read {
		if path.Dir(c) == dir && !slices.Contains(found, c) && s.tsConfigOf(t, c).aliases {
			return c
		}
	}
	return ""
}

// wholeProject readies a tsserver for a question about the whole project,
// asked at file or at none, and says on the answer when not all of it could
// be. done lets go of what was held for this search alone, and must be
// called, also after an error. l is what was listed. The caller holds the
// server's turn.
func (q *asked) wholeProject(ctx context.Context, file string) (done func(), l tsListing, err error) {
	s, sess := q.s, q.sess
	done = func() {}
	if sess.ts == nil {
		return done, l, nil
	}
	l, err = s.tsFiles(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return done, l, err
		}
		q.meta.Truncated = true
		q.meta.Message = beside(q.meta.Message, fmt.Sprintf("the project's files could not be listed (%v), so only the projects TypeScript has loaded were searched", err))
		return done, l, nil
	}
	var search tsSearch
	loose := s.absPath(path.Join(s.pair.Dir, tsLooseName))
	done = func() {
		// The query's bound may have passed; all is still let go.
		cctx, cancel := s.m.withBound(context.WithoutCancel(ctx), s.m.opts.SyncTimeout)
		defer cancel()
		if len(search.loose) > 0 {
			_ = s.tsCloseProject(cctx, sess, loose)
		}
		s.syncMu.Lock()
		defer s.syncMu.Unlock()
		for _, uri := range search.opened {
			s.closeDoc(cctx, sess, uri)
		}
		if len(search.loose) > 0 {
			s.tsReopen(cctx, sess)
		}
	}
	if err := s.tsLoad(ctx, sess, l, s.tsPlan(sess.ts, l, file), file, &search); err != nil {
		return done, l, err
	}
	if len(search.loose) > 0 {
		var info tsProjectInfo
		err := s.tsOpenProject(ctx, sess, loose, search.loose, maps.Clone(tsLooseOptions))
		if err == nil {
			err = tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": s.absPath(search.loose[0]), "projectFileName": loose, "needFileNameList": false}, &info)
		}
		if err != nil && !refused(err) {
			return done, l, err
		}
		if info.LanguageServiceDisabled {
			search.missed = append(search.missed, "the files of no project hold too much JavaScript to search")
		}
	}
	q.meta.Message = beside(q.meta.Message, search.aliases)
	if len(search.missed) > 0 {
		q.meta.Truncated = true
		q.meta.Message = beside(q.meta.Message, "uses may be missing: "+strings.Join(search.missed, "; "))
	}
	return done, l, nil
}

// tsReopen closes and opens each document, so that tsserver finds its
// project again: holding a project of loose files that import one takes it
// from a project nothing else holds. The caller holds syncMu.
func (s *server) tsReopen(ctx context.Context, sess session) {
	for _, uri := range slices.Sorted(maps.Keys(s.docs)) {
		abs, ok := uriPath(uri)
		if !ok {
			continue
		}
		rel, _ := placeFile(s.m.ws.Root(), abs)
		used := s.docs[uri].used
		s.closeDoc(ctx, sess, uri)
		if s.openDoc(ctx, sess, rel) == nil {
			s.docs[uri].used = used
		}
	}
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
