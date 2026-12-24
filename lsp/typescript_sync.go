package lsp

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// tsserver watches the disk, but answers from before a change for a moment
// after it, so it is told of each. Loading a large project again takes
// seconds and as much memory once more, so a changed source is read again
// alone, and the projects are loaded again only when a config or package
// file, or the list of files, has changed.

const (
	// maxTSReads is the most changed files read again one by one; past it
	// everything is.
	maxTSReads = 500
)

// tsChanges is what has changed in a pair's directory since the last look.
type tsChanges struct {
	changed []string // names relative to the workspace root
	gone    func(rel string) bool
	made    func(rel string) bool // the file is new
	// others were changed by a move of the last commit, are clean now and
	// were clean before, so what became of them is not known.
	others []watchedChange
}

// tsReads says whether a file is one a tsserver may read.
func (s *server) tsReads(rel string) bool {
	if tsSkipped(rel, true) {
		return false
	}
	return slices.Contains(tsSourceExts, path.Ext(rel)) || path.Ext(rel) == ".json" || tsProjectFile(rel)
}

// tsProjectFile says whether a change to a file may change what the
// projects are or where their imports lead.
func tsProjectFile(rel string) bool {
	switch base := path.Base(rel); base {
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "yarn.lock":
		return true
	default:
		return tsConfigName(base)
	}
}

// tsConfigName says whether a name is one a TypeScript config file has.
func tsConfigName(base string) bool {
	return (strings.HasPrefix(base, "tsconfig") || strings.HasPrefix(base, "jsconfig")) && strings.HasSuffix(base, ".json")
}

// tsTell brings tsserver up to the changes. The open documents have been
// sent their new content already. The caller holds the server's turn.
func (s *server) tsTell(ctx context.Context, sess session, c tsChanges) error {
	changed := slices.DeleteFunc(slices.Clone(c.changed), func(rel string) bool { return !s.tsReads(rel) })
	// A config may be extended under any name.
	extended := func(rel string) bool {
		for _, config := range sess.ts.configs {
			if slices.Contains(config.extended, rel) {
				return true
			}
		}
		return false
	}
	again := len(changed) > maxTSReads ||
		slices.ContainsFunc(changed, func(rel string) bool { return c.gone(rel) || c.made(rel) || tsProjectFile(rel) || extended(rel) }) ||
		slices.ContainsFunc(c.others, func(w watchedChange) bool {
			abs, ok := uriPath(w.URI)
			if !ok {
				return false
			}
			rel, outside := placeFile(s.m.ws.Root(), abs)
			return !outside && s.tsReads(rel)
		})
	if again {
		return s.tsReload(ctx, sess)
	}
	for _, rel := range changed {
		// An open document is as it was sent; it can change what its
		// project lists all the same.
		sess.ts.info = nil
		if _, open := s.docs[fileURI(s.absPath(rel))]; open {
			continue
		}
		file := s.absPath(rel)
		if err := tsRequest(ctx, sess.conn, "reload", map[string]any{"file": file, "tmpfile": file}, nil); err != nil {
			return err
		}
	}
	return nil
}

// tsReload has tsserver read everything again, and the projects held for
// searches loaded anew at the next one. They are let go first, so that the
// old and the new of each are not in memory at once. The caller holds the
// server's turn.
func (s *server) tsReload(ctx context.Context, sess session) error {
	t := sess.ts
	for _, c := range t.held {
		if err := s.tsCloseProject(ctx, sess, s.absPath(c)+tsHeldSuffix); err != nil && !refused(err) {
			return err
		}
	}
	t.held, t.info, t.configs, t.packages, t.listed = nil, nil, nil, nil, ""
	return tsRequest(ctx, sess.conn, "reloadProjects", nil, nil)
}

// tsNew says which of the changed files are new: untracked or deleted at
// the last look, or added to git since the last commit.
func (s *server) tsNew(ctx context.Context, changed []string, last map[string]string, untracked map[string]bool) map[string]bool {
	out := map[string]bool{}
	var unnamed []string // clean at the last look, and known to git
	for _, rel := range changed {
		switch prev, in := last[rel]; {
		case in:
			out[rel] = prev == "absent"
		case untracked[rel]:
			out[rel] = true
		default:
			unnamed = append(unnamed, rel)
		}
	}
	if len(unnamed) == 0 {
		return out
	}
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	raw, code, ok := s.git(bctx, "diff", "--name-only", "--no-renames", "--relative", "--diff-filter=A", "-z", "HEAD")
	added := map[string]bool{}
	for _, p := range splitNUL(raw) {
		added[path.Join(s.pair.Dir, p)] = true
	}
	for _, rel := range unnamed {
		// Where git cannot say, any of them may be.
		out[rel] = !ok || code != 0 || added[rel]
	}
	return out
}

// A tsStamp is what a listing tells of a file without reading it.
type tsStamp struct {
	size int64
	mod  int64
}

// tsScan lists the size and time of every file under the pair's directory
// that a tsserver may read, installed and hidden ones apart. complete is
// false when not all of them could be listed.
func (s *server) tsScan(ctx context.Context) (stamps map[string]tsStamp, complete bool) {
	base := s.pair.Dir
	if base == "" {
		base = "."
	}
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	stamps, complete = map[string]tsStamp{}, true
	entries := 0
	err := fs.WalkDir(s.m.ws.FS(), base, func(p string, d fs.DirEntry, err error) error {
		if bctx.Err() != nil {
			return bctx.Err()
		}
		if err != nil {
			complete = false
			return nil
		}
		if entries++; entries > maxTSEntries {
			complete = false
			return fs.SkipAll
		}
		if d.IsDir() {
			if n := d.Name(); p != base && (n == "node_modules" || strings.HasPrefix(n, ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !slices.Contains(tsSourceExts, path.Ext(p)) && path.Ext(p) != ".json" && !tsProjectFile(p) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				complete = false
			}
			return nil
		}
		stamps[p] = tsStamp{size: info.Size(), mod: info.ModTime().UnixNano()}
		return nil
	})
	return stamps, complete && err == nil
}

// tsSyncWithoutGit tells a tsserver of the changes in a place where git
// cannot say what they are, by the size and time of its files. The caller
// holds syncMu and the server's turn.
func (s *server) tsSyncWithoutGit(ctx context.Context, sess session) (behind bool, note string) {
	t := sess.ts
	now, complete := s.tsScan(ctx)
	last := t.stamps
	if complete {
		t.stamps = now
	}
	switch {
	case !complete:
		return true, "the files here could not all be listed, so the language server may not have seen the latest changes"
	case last == nil && !s.baselined:
		return false, "" // the first look, before anything was loaded
	case last == nil:
		// git said what had changed until now.
		if s.tsReload(ctx, sess) != nil {
			return true, noteUntold
		}
		return true, noteUnlisted
	}
	c := tsChanges{
		gone: func(rel string) bool { _, ok := now[rel]; return !ok },
		made: func(rel string) bool { _, ok := last[rel]; return !ok },
	}
	for rel, stamp := range now {
		if prev, in := last[rel]; !in || prev != stamp {
			c.changed = append(c.changed, rel)
		}
	}
	for rel := range last {
		if _, ok := now[rel]; !ok {
			c.changed = append(c.changed, rel)
		}
	}
	slices.Sort(c.changed)
	for _, rel := range c.changed {
		uri := fileURI(s.absPath(rel))
		if _, open := s.docs[uri]; !open {
			continue
		}
		if c.gone(rel) {
			s.closeDoc(ctx, sess, uri)
			continue
		}
		if err := s.openDoc(ctx, sess, rel); err != nil {
			return true, noteUntold
		}
	}
	if s.tsTell(ctx, sess, c) != nil {
		return true, noteUntold
	}
	return false, ""
}
