package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// tsserver searches the projects it has loaded and no other. A project is
// loaded when a file of it is opened, and a project with no config file
// holds the open files and what they import. So before references, a rename
// or a search of the workspace's symbols, every tsconfig.json and
// jsconfig.json under the pair's directory is loaded, and the sources none
// of them lists are held, for that one search, in a project of their own.

const (
	// maxTSConfigs bounds the config files loaded.
	maxTSConfigs = 200
	// maxTSEntries bounds the directory entries read to list a project
	// that git cannot list.
	maxTSEntries = 200000
	// The suffixes of the names tsserver is given for the projects it is
	// told to hold. No file of these names is written.
	tsHeldSuffix = ".agentecosystem"
	tsLooseName  = ".agentecosystem-loose"
)

var tsSourceExts = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// tsListing is what a pair's directory holds, by names relative to the
// workspace root.
type tsListing struct {
	configs  []string // tsconfig.json and jsconfig.json
	packages []string // package.json
	sources  []string
	cut      bool // there is more than was listed
}

// tsSkipped says whether a file is not one of the project's own: installed,
// built or hidden. git's listing leaves out what it ignores, so only a
// listing without it also leaves out the usual names of build output.
func tsSkipped(rel string, git bool) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts[:len(parts)-1] {
		switch p {
		case "node_modules", "bower_components", "jspm_packages", "dist":
			return true
		case "build", "out", "coverage":
			if !git {
				return true
			}
		}
		if strings.HasPrefix(p, ".") {
			return true
		}
	}
	return false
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
		if tsSkipped(n, git) {
			continue
		}
		rel := path.Join(s.pair.Dir, n)
		switch base := path.Base(n); {
		case base == "tsconfig.json" || base == "jsconfig.json":
			l.configs = append(l.configs, rel)
		case base == "package.json":
			l.packages = append(l.packages, rel)
		case slices.Contains(tsSourceExts, path.Ext(base)) && !strings.HasSuffix(base, ".min.js"):
			sources = append(sources, rel)
		}
	}
	have := make(map[string]bool, len(sources))
	for _, n := range sources {
		have[n] = true
	}
	sources = slices.DeleteFunc(sources, func(n string) bool { return tsCompiled(n, have) })
	slices.Sort(l.configs)
	slices.Sort(l.packages)
	slices.Sort(sources)
	l.configs, l.sources = slices.Compact(l.configs), slices.Compact(sources)
	if len(l.configs) > maxTSConfigs {
		l.configs, l.cut = l.configs[:maxTSConfigs], true
	}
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
	var names []string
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
	return l, nil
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

// tsLoadConfigs loads the listing's configured projects and finds the
// sources none of them lists. The caller holds the server's turn.
func (s *server) tsLoadConfigs(ctx context.Context, sess session, l tsListing) error {
	t := sess.ts
	listed := l.key()
	if listed == t.listed && !t.dirty {
		return nil
	}
	for _, c := range t.configs {
		if !slices.Contains(l.configs, c) {
			if err := s.tsCloseProject(ctx, sess, s.absPath(c)+tsHeldSuffix); err != nil && !refused(err) {
				return err
			}
		}
	}
	held := t.configs
	t.configs, t.listed, t.missed = nil, "", nil
	covered := map[string]bool{}
	var failed []string
	for _, c := range l.configs {
		abs := s.absPath(c)
		var err error
		if !slices.Contains(held, c) {
			err = s.tsOpenProject(ctx, sess, abs+tsHeldSuffix, []string{c}, map[string]any{})
		}
		var info tsProjectInfo
		if err == nil {
			t.configs = append(t.configs, c)
			err = tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": abs, "projectFileName": abs, "needFileNameList": true}, &info)
		}
		switch {
		case err != nil && !refused(err):
			return err
		case err != nil || info.LanguageServiceDisabled:
			failed = append(failed, c)
		}
		for _, f := range info.FileNames {
			covered[f] = true
		}
	}
	if len(failed) > 0 {
		t.missed = append(t.missed, "TypeScript could not load the project of "+gist(strings.Join(failed, ", ")))
	}
	t.loose = nil
	for _, f := range l.sources {
		if !covered[s.absPath(f)] {
			t.loose = append(t.loose, f)
		}
	}
	t.listed, t.dirty = listed, false
	return nil
}

// key names a listing: the projects are loaded again when it changes.
func (l tsListing) key() string {
	return strings.Join(l.configs, "\x00") + "\x00\x00" + strings.Join(l.sources, "\x00")
}

// wholeProject readies a tsserver for a question about the whole project,
// and says on the answer when not all of it could be. done ends the project
// of loose files, so that no other answer is given under its options; it
// must be called, also after an error. The caller holds the server's turn.
func (q *asked) wholeProject(ctx context.Context) (done func(), err error) {
	s, sess := q.s, q.sess
	done = func() {}
	if sess.ts == nil {
		return done, nil
	}
	l, err := s.tsFiles(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return done, err
		}
		q.meta.Message = beside(q.meta.Message, fmt.Sprintf("the project's files could not be listed (%v), so only the projects TypeScript has loaded were searched", err))
		return done, nil
	}
	// A file that is new to the list may not yet be in its project.
	if t := sess.ts; t.listed != "" && t.listed != l.key() {
		if err := s.tsReload(ctx, sess); err != nil {
			return done, err
		}
	}
	if err := s.tsLoadConfigs(ctx, sess, l); err != nil {
		return done, err
	}
	missed := slices.Clone(sess.ts.missed)
	if l.cut {
		missed = append(missed, "the project has more files than are loaded")
	}
	if len(sess.ts.loose) > 0 {
		name := s.absPath(path.Join(s.pair.Dir, tsLooseName))
		done = func() {
			// The query's bound may have passed; the project is still closed.
			cctx, cancel := s.m.withBound(context.WithoutCancel(ctx), s.m.opts.SyncTimeout)
			defer cancel()
			_ = s.tsCloseProject(cctx, sess, name)
		}
		var info tsProjectInfo
		err := s.tsOpenProject(ctx, sess, name, sess.ts.loose, tsLooseOptions)
		if err == nil {
			first := s.absPath(sess.ts.loose[0])
			err = tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": first, "projectFileName": name, "needFileNameList": false}, &info)
		}
		if err != nil && !refused(err) {
			return done, err
		}
		if info.LanguageServiceDisabled {
			missed = append(missed, "the files no tsconfig.json lists hold too much JavaScript to search")
		}
	}
	if len(missed) > 0 {
		q.meta.Truncated = true
		q.meta.Message = beside(q.meta.Message, "uses may be missing: "+strings.Join(missed, "; "))
	}
	return done, nil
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
	done, err := q.wholeProject(ctx)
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
		if !strings.Contains(err.Error(), "No Project") {
			return nil, err
		}
		q.meta.Message = beside(q.meta.Message, "TypeScript has no project here: no tsconfig.json, jsconfig.json or source file under "+s.describe())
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
