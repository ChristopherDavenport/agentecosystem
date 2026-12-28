package lsp

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
)

// tsserver watches the disk, but answers from before a change for a moment
// after it, and git does not name every file it may read: ignored ones, and
// those of repositories within the place. So before each query the size and
// time of every file are compared with what they were, with git's hash of
// those it says differ from the last commit, and tsserver is told of what
// differs. Loading a large project again takes seconds and as much memory
// once more, so a changed source is read again alone, and everything only
// when a config or package file, or the list of files, has changed.

// maxTSReads is the most changed files read again one by one; past it
// everything is.
const maxTSReads = 500

// A tsStamp is what is known of a file without reading it.
type tsStamp struct {
	size, mod int64
	hash      string // of those git says differ from the last commit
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

// stamp is what a file of the place is now; false when it is not there.
func (s *server) stamp(rel string) (tsStamp, bool) {
	info, err := fs.Stat(s.m.ws.FS(), rel)
	if err != nil || info.IsDir() {
		return tsStamp{}, false
	}
	return tsStamp{size: info.Size(), mod: info.ModTime().UnixNano()}, true
}

// tsNote records a file the server was told of or has answered about, so
// that a change to it is seen wherever it is.
func (s *server) tsNote(rel string) {
	s.mu.Lock()
	t := s.ts
	s.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.seen[rel]; ok {
		return
	}
	if stamp, ok := s.stamp(rel); ok {
		if t.seen == nil {
			t.seen = map[string]tsStamp{}
		}
		t.seen[rel] = stamp
	}
}

// tsScan stamps every file under the pair's directory that a tsserver may
// read, installed and hidden ones apart. complete is false when not all of
// them could be listed.
func (s *server) tsScan(ctx context.Context) (stamps map[string]tsStamp, complete bool) {
	base := s.pair.Dir
	if base == "" {
		base = "."
	}
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	stamps, complete = map[string]tsStamp{}, true
	entries := 0
	fsys := s.m.ws.FS()
	var visit fs.WalkDirFunc
	visit = func(p string, d fs.DirEntry, err error) error {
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
		if d.Type()&fs.ModeSymlink != 0 && d.Name() != "node_modules" && !strings.HasPrefix(d.Name(), ".") && agentworkspace.FollowsDir(fsys, p) {
			return fs.WalkDir(fsys, p, visit)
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
	}
	err := fs.WalkDir(fsys, base, visit)
	return stamps, complete && err == nil
}

// tsSync tells a tsserver of what has changed since the last query. The
// caller holds syncMu and the server's turn.
func (s *server) tsSync(ctx context.Context, sess session) (behind bool, note string) {
	t := sess.ts
	now, complete := s.tsScan(ctx)
	last := t.stamps
	// What was seen and the walk does not reach is looked at by name.
	t.mu.Lock()
	for rel, then := range t.seen {
		if _, walked := now[rel]; walked {
			delete(t.seen, rel)
			continue
		}
		stamp, there := s.stamp(rel)
		if there {
			now[rel] = stamp
		} else {
			delete(t.seen, rel) // gone, which is told once
		}
		if _, ok := last[rel]; !ok && last != nil {
			last[rel] = then
		}
	}
	t.mu.Unlock()
	for rel, stamp := range now {
		// A file that is committed is listed no more, and holds what it
		// held, so the last hash stands while its size and time do.
		if stamp.hash = s.listing[rel]; stamp.hash == "" {
			if prev := last[rel]; prev.size == stamp.size && prev.mod == stamp.mod {
				stamp.hash = prev.hash
			}
		}
		now[rel] = stamp
	}
	// An open document is compared by its content, whatever its stamp.
	edited := false
	for _, uri := range slices.Sorted(maps.Keys(s.docs)) {
		abs, ok := uriPath(uri)
		if !ok {
			continue
		}
		rel, _ := placeFile(s.m.ws.Root(), abs)
		version := s.docs[uri].version
		if _, ok := s.stamp(rel); !ok {
			s.closeDoc(ctx, sess, uri)
			edited = true
			continue
		}
		if err := s.openDoc(ctx, sess, rel); err != nil {
			return true, noteUntold
		}
		edited = edited || s.docs[uri].version != version
	}
	if !complete {
		return true, "the files here could not all be listed, so the language server may not have seen the latest changes"
	}
	t.stamps = now
	if last == nil {
		return false, "" // the first look, before anything was loaded
	}
	var changed []string
	// A config may be extended under any name.
	extended := func(rel string) bool {
		for _, config := range t.configs {
			if slices.Contains(config.extended, rel) {
				return true
			}
		}
		return false
	}
	again := false
	// A file that is new or gone changes what the projects hold, one a
	// build made does not.
	listed := func(rel string) {
		if tsBuildDir(rel, true) == "" {
			again = true
		}
		changed = append(changed, rel)
	}
	for rel, stamp := range now {
		switch prev, in := last[rel]; {
		case !in:
			listed(rel)
		case prev != stamp:
			changed = append(changed, rel)
			again = again || tsProjectFile(rel) || extended(rel)
		}
	}
	for rel := range last {
		if _, ok := now[rel]; !ok {
			listed(rel)
		}
	}
	switch {
	case again || len(changed) > maxTSReads:
		if s.tsReload(ctx, sess) != nil {
			return true, noteUntold
		}
		return false, ""
	case len(changed) == 0 && !edited:
		return false, ""
	}
	// What a project lists may have changed all the same.
	t.info = nil
	slices.Sort(changed)
	for _, rel := range changed {
		if _, open := s.docs[fileURI(s.absPath(rel))]; open {
			continue
		}
		file := s.absPath(rel)
		if err := tsRequest(ctx, sess.conn, "reload", map[string]any{"file": file, "tmpfile": file}, nil); err != nil {
			return true, noteUntold
		}
	}
	return false, ""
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
	t.held, t.info, t.configs = nil, nil, nil
	return tsRequest(ctx, sess.conn, "reloadProjects", nil, nil)
}
