package lsp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// A published is the latest publishDiagnostics for one document.
type published struct {
	version *int
	seq     int
	items   []rawDiagnostic
	cut     int // diagnostics dropped past the per-file bound
}

// A wanted is the version of a document just sent, and how many
// publishes had arrived by then. A publish settles it when it names a
// version at least as new, or, with no version, arrives after.
type wanted struct {
	version int
	seq     int
}

type rawPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type rawRange struct {
	Start rawPosition `json:"start"`
	End   rawPosition `json:"end"`
}

type rawDiagnostic struct {
	Range    rawRange        `json:"range"`
	Severity int             `json:"severity"`
	Code     json.RawMessage `json:"code"`
	Source   string          `json:"source"`
	Message  string          `json:"message"`
}

// maxSourceBytes bounds the source and the code of a stored diagnostic.
const maxSourceBytes = 256

// clipDiagnostic bounds the text of a diagnostic when it arrives, so what
// is stored is bounded in bytes and not only in count.
func clipDiagnostic(d rawDiagnostic) rawDiagnostic {
	var cut bool
	if d.Message, cut = clipBytes(d.Message, maxDiagnosticMessageBytes); cut {
		d.Message += "..."
	}
	d.Source, _ = clipBytes(d.Source, maxSourceBytes)
	if len(d.Code) > 0 {
		code, _ := clipBytes(codeText(d.Code), maxSourceBytes)
		if b, err := json.Marshal(code); err == nil {
			d.Code = b
		}
	}
	return d
}

// keepFirst keeps the n most severe diagnostics, in the order the server
// gave them among equals, and says how many it dropped.
func keepFirst(items []rawDiagnostic, n int) ([]rawDiagnostic, int) {
	if len(items) <= n {
		return items, 0
	}
	kept := slices.Clone(items)
	slices.SortStableFunc(kept, func(a, b rawDiagnostic) int {
		ra, _ := severityOf(a.Severity)
		rb, _ := severityOf(b.Severity)
		return ra - rb
	})
	return kept[:n], len(items) - n
}

// bounded cuts one document's diagnostics, as they arrive, to the bounds
// on what is kept, and says how many it dropped.
func (s *server) bounded(items []rawDiagnostic) ([]rawDiagnostic, int) {
	items, cut := keepFirst(items, s.m.opts.MaxItemsKept)
	for i := range items {
		items[i] = clipDiagnostic(items[i])
	}
	return items, cut
}

// notification handles what the server sends without being asked.
func (s *server) notification(method string, params json.RawMessage) {
	switch method {
	case "textDocument/publishDiagnostics":
		var p struct {
			URI         string          `json:"uri"`
			Version     *int            `json:"version"`
			Diagnostics []rawDiagnostic `json:"diagnostics"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		abs, isFile := uriPath(p.URI)
		if !isFile {
			return
		}
		if _, outside := placeFile(s.root, abs); outside {
			return // only files under the pair's root are kept
		}
		items, cut := s.bounded(p.Diagnostics)
		s.dmu.Lock()
		s.pubSeq++
		_, wantedURI := s.want[p.URI]
		_, known := s.diags[p.URI]
		switch {
		case !known && !wantedURI && len(s.diags) >= s.m.opts.MaxFilesKept:
			s.filesDropped++
		case len(items) == 0 && !wantedURI:
			delete(s.diags, p.URI)
		default:
			s.diags[p.URI] = &published{version: p.Version, seq: s.pubSeq, items: items, cut: cut}
		}
		old := s.wake
		s.wake = make(chan struct{})
		s.dmu.Unlock()
		close(old)
	case "window/logMessage", "window/showMessage":
		var p struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(params, &p) == nil && p.Message != "" {
			s.log(p.Message)
		}
	}
}

// settledLocked says whether the server has answered for the version of
// uri last sent. The caller holds dmu.
func (s *server) settledLocked(uri string) bool {
	w, ok := s.want[uri]
	if !ok {
		return true
	}
	p := s.diags[uri]
	if p == nil {
		return false
	}
	if p.version != nil {
		return *p.version >= w.version
	}
	return p.seq > w.seq
}

// waitSettled waits until the server has answered for the last version
// sent of every uri, or the bound passes, or the server ends. It returns
// the uris still unanswered.
func (s *server) waitSettled(ctx context.Context, sess session, uris []string) []string {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SettleTimeout)
	defer cancel()
	for {
		s.dmu.Lock()
		var open []string
		for _, u := range uris {
			if !s.settledLocked(u) {
				open = append(open, u)
			}
		}
		wake := s.wake
		s.dmu.Unlock()
		if len(open) == 0 {
			return nil
		}
		select {
		case <-wake:
		case <-bctx.Done():
			return open
		case <-sess.conn.Done():
			return open
		}
	}
}

// quietFor is how long a server has published nothing before what it has published
// is taken for all: it gives the files it looked at together one after another.
const quietFor = 50 * time.Millisecond

// waitAll is waitSettled for every document the server holds. When it was told of
// changed files, or has a document to answer for, it waits on until the server is
// quiet, since either may have broken a file no query has named.
func (s *server) waitAll(ctx context.Context, sess session) (open []string, err error) {
	ctx, cancel := s.m.withBound(ctx, s.m.opts.SettleTimeout)
	defer cancel()
	resent, err := s.resend(ctx, sess)
	if err != nil {
		return nil, err
	}
	uris := s.syncedDocs()
	s.dmu.Lock()
	settled := !slices.ContainsFunc(uris, func(u string) bool { return !s.settledLocked(u) })
	s.dmu.Unlock()
	if settled && !resent {
		return nil, nil
	}
	if open = s.waitSettled(ctx, sess, uris); len(open) > 0 {
		return open, nil
	}
	for {
		s.dmu.Lock()
		wake := s.wake
		s.dmu.Unlock()
		select {
		case <-wake:
		case <-time.After(quietFor):
			return nil, nil
		case <-ctx.Done():
			return uris, nil
		case <-sess.conn.Done():
			return uris, nil
		}
	}
}

func hashText(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// readFile reads a file of the place through its file system.
func (s *server) readFile(rel string) ([]byte, error) {
	return agentworkspace.Read(s.m.ws, rel, s.m.opts.MaxFileBytes)
}

// hashFile returns the hash of a file's content and the content. A file
// that is gone hashes as "absent"; one that cannot be read, or is over
// the bound, as "unreadable", with no content.
func (s *server) hashFile(rel string) (string, []byte) {
	b, err := s.readFile(rel)
	switch {
	case err == nil:
		return hashText(b), b
	case errors.Is(err, fs.ErrNotExist):
		return "absent", nil
	default:
		return "unreadable", nil
	}
}

func (s *server) absPath(rel string) string { return path.Join(s.m.ws.Root(), rel) }

// prepare tells the server what it must know before a query: the files
// that changed in the place since the last look, and the file the query
// names. It says whether the listing of changed files was skipped.
func (s *server) prepare(ctx context.Context, sess session, file string) (behind bool, note string, err error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	behind, note = s.syncListing(ctx, sess)
	if s.pair.Pyright {
		s.pyReload(ctx, sess)
	}
	if sess.ts != nil {
		// git's listing serves only to say what differs from the commit.
		behind, note = s.tsSync(ctx, sess)
	}
	if file != "" {
		if err := s.openDoc(ctx, sess, file); err != nil {
			return behind, note, err
		}
		if sess.ts != nil {
			s.tsKeepFew(ctx, sess, fileURI(s.absPath(file)))
		}
	}
	return behind, note, nil
}

// openDoc opens a file on the server, or sends its new content when it
// differs from what was sent. The caller holds syncMu.
func (s *server) openDoc(ctx context.Context, sess session, rel string) error {
	text, err := s.readFile(rel)
	if err != nil {
		return &notAnswered{state: StateReady, msg: fmt.Sprintf("cannot read %s: %v", rel, err)}
	}
	return s.syncText(ctx, sess, rel, text)
}

func (s *server) syncText(ctx context.Context, sess session, rel string, text []byte) error {
	uri := fileURI(s.absPath(rel))
	hash := hashText(text)
	if s.pair.TSServer {
		s.tsNote(rel)
	}
	d, open := s.docs[uri]
	s.told = s.told && open && d.hash == hash
	switch {
	case !open:
		d = &document{version: 1, hash: hash}
		s.noteSent(uri, d.version)
		if err := sess.conn.Notify(ctx, "textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": s.pair.languageID(rel),
				"version":    d.version,
				"text":       string(text),
			},
		}); err != nil {
			return err
		}
		s.docs[uri] = d
	case d.hash != hash:
		next := d.version + 1
		s.noteSent(uri, next)
		if err := sess.conn.Notify(ctx, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": next},
			"contentChanges": []map[string]any{{"text": string(text)}},
		}); err != nil {
			return err
		}
		d.version, d.hash = next, hash
	}
	return nil
}

// resend sends a document once more, as a new version, when the server was told of
// changed files and sent no document since. A server answers for a version when it
// has looked at what it was told before it, and never says that it has looked at a
// file it was only told of. With no document open one of the changed files is sent.
func (s *server) resend(ctx context.Context, sess session) (bool, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if !s.told {
		return false, nil
	}
	var files []string
	for uri := range s.docs {
		abs, _ := uriPath(uri)
		rel, _ := placeFile(s.m.ws.Root(), abs)
		files = append(files, rel)
	}
	if len(files) == 0 {
		files = slices.DeleteFunc(slices.Collect(maps.Keys(s.listing)), func(rel string) bool { return !s.covers(rel) })
	}
	slices.Sort(files)
	for _, rel := range files {
		text, err := s.readFile(rel)
		if err != nil {
			continue
		}
		if d := s.docs[fileURI(s.absPath(rel))]; d != nil {
			d.hash = ""
		}
		return true, s.syncText(ctx, sess, rel, text)
	}
	return false, nil
}

// closeDoc closes a document on the server. The caller holds syncMu.
func (s *server) closeDoc(ctx context.Context, sess session, uri string) {
	_ = sess.conn.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": uri}})
	delete(s.docs, uri)
	s.dmu.Lock()
	delete(s.want, uri)
	s.dmu.Unlock()
}

func (s *server) noteSent(uri string, version int) {
	s.dmu.Lock()
	s.want[uri] = wanted{version: version, seq: s.pubSeq}
	s.dmu.Unlock()
}

// A gitState is what git says about the working trees of the server's
// repositories, every file named relative to the workspace root.
type gitState struct {
	heads   map[string]string // each repository's HEAD, an object id, empty with no commits
	changed []string          // the trees against HEAD (staged changes included) and untracked files
	moved   []string          // the files that differ between the last HEAD and this one
	// untracked are the changed files git does not know yet.
	untracked map[string]bool
	// lost is true when a HEAD moved and git no longer has the last one,
	// as after rewritten history or a gc, so what moved cannot be told.
	lost bool
}

// maxRepos is the most repositories one server's changes are listed from.
const maxRepos = 32

// repoDirs are the directories git is asked about for one server.
type repoDirs struct {
	dirs []string
	// own is true when the first is the pair's own directory, which is in a
	// work tree.
	own bool
	// missed is true when the server covers files that are in none of them.
	missed bool
}

// findRepos finds the directories whose repositories hold what the server
// serves: the pair's own when it is in a work tree, and those of the links a
// walk enters below it (agentworkspace.FollowsDir), whose files the pair's
// repository does not list. When the pair's own is in none, as a go.work's
// beside the repositories it names, each repository below it is one.
func (s *server) findRepos(ctx context.Context) repoDirs {
	var r repoDirs
	if r.own = s.inWorkTree(ctx, s.pair.Dir); r.own {
		r.dirs = append(r.dirs, s.pair.Dir)
	}
	fsys := s.m.ws.FS()
	// This runs before every query, and below the pair's own repository it looks
	// for links alone.
	var opts walk.Options
	if r.own {
		opts.MaxDepth = 4
	}
	var links []string // those entered
	rep, err := walk.DirsFrom(ctx, fsys, s.pair.Dir, opts, func(dir string, entries []fs.DirEntry) bool {
		atLink := dir != s.pair.Dir && agentworkspace.FollowsDir(fsys, dir)
		if atLink {
			links = append(links, dir)
		}
		if r.own && !atLink && !slices.ContainsFunc(links, func(l string) bool { return walk.Within(dir, l) }) {
			return true // listed with the pair's own
		}
		repo := slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
			return e.Name() == ".git" && (e.IsDir() || e.Type().IsRegular())
		})
		// A link can lead below a repository's top.
		if repo || atLink && s.inWorkTree(ctx, dir) {
			if len(r.dirs) == maxRepos {
				r.missed = true
			} else {
				r.dirs = append(r.dirs, dir)
			}
			return false
		}
		r.missed = r.missed || slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
			return e.Type().IsRegular() && s.covers(path.Join(dir, e.Name()))
		})
		return true
	})
	slices.SortFunc(r.dirs, walk.Compare)
	// Of a large repository of its own the walk sees a part, as discovery does.
	r.missed = r.missed || err != nil || rep.DirsCut && !r.own
	return r
}

// git runs git in the pair's directory through the place. ok is false
// when it could not be run or timed out.
func (s *server) git(ctx context.Context, args ...string) (out []byte, code int, ok bool) {
	return s.gitIn(ctx, s.pair.Dir, args...)
}

// gitIn is git in another directory.
func (s *server) gitIn(ctx context.Context, dir string, args ...string) (out []byte, code int, ok bool) {
	o, err := s.m.ws.Exec(ctx, agentworkspace.Command{
		Args:    append([]string{"git"}, args...),
		Dir:     dir,
		Timeout: s.m.opts.SyncTimeout,
	})
	if err != nil || o == nil || o.TimedOut {
		return nil, 0, false
	}
	return o.Stdout, o.ExitCode, true
}

func (s *server) inWorkTree(ctx context.Context, dir string) bool {
	out, code, ok := s.gitIn(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return ok && code == 0 && strings.TrimSpace(string(out)) == "true"
}

func splitNUL(b []byte) []string {
	var out []string
	for _, p := range bytes.Split(b, []byte{0}) {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

// listGit asks the place which files of the server's repositories differ
// from HEAD, with the staged ones, which are not yet untracked ones, and
// which differ between the last HEAD and this one when it moved. It returns
// ok false when git cannot say (no git, no repository, a timeout) and over
// true when the answer names more files than the sync bound.
//
// Files git ignores are never listed: ignored generated files stay
// unseen by the sync. The caller holds syncMu.
func (s *server) listGit(ctx context.Context) (g gitState, over, ok bool) {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	// Beside its repositories a pair's directory holds little, so they are
	// looked for each time. Within one that is a walk over all of it.
	if !s.baselined || !s.repos.own {
		s.repos = s.findRepos(bctx)
	}
	if len(s.repos.dirs) == 0 {
		return g, false, false
	}
	type listed struct {
		r  repoState
		ok bool
	}
	each := make([]listed, len(s.repos.dirs))
	var wg sync.WaitGroup
	for i, dir := range s.repos.dirs {
		wg.Go(func() { each[i].r, each[i].ok = s.listRepo(bctx, dir, s.heads[dir]) })
	}
	wg.Wait()
	g.heads, g.untracked = map[string]string{}, map[string]bool{}
	for i, dir := range s.repos.dirs {
		if !each[i].ok {
			return gitState{}, false, false
		}
		r := each[i].r
		g.heads[dir] = r.head
		g.lost = g.lost || r.lost
		for _, p := range r.changed {
			g.changed = append(g.changed, path.Join(dir, p))
		}
		for _, p := range r.moved {
			g.moved = append(g.moved, path.Join(dir, p))
		}
		for _, p := range r.untracked {
			g.untracked[path.Join(dir, p)] = true
		}
	}
	if !s.repos.own && s.pair.Ecosystem == "go" {
		// In no repository, and what makes one workspace of them.
		g.changed = append(g.changed, path.Join(s.pair.Dir, "go.work"))
	}
	return g, len(g.changed)+len(g.moved) > s.m.opts.MaxSyncFiles, true
}

// A repoState is gitState of one repository, its files named relative to the
// directory it was asked in.
type repoState struct {
	head                      string
	changed, moved, untracked []string
	lost                      bool
}

// listRepo is listGit in one directory, whose HEAD was oldHead.
func (s *server) listRepo(ctx context.Context, dir, oldHead string) (r repoState, ok bool) {
	if out, code, ok := s.gitIn(ctx, dir, "rev-parse", "--verify", "-q", "HEAD"); ok && code == 0 {
		r.head = strings.TrimSpace(string(out))
	} else if !ok {
		return r, false
	}
	var paths []string
	if r.head != "" {
		out, code, ok := s.gitIn(ctx, dir, "diff", "--name-only", "--no-renames", "--relative", "-z", "HEAD")
		if !ok || code != 0 {
			return r, false
		}
		paths = splitNUL(out)
	} else {
		// No commits: the index is the best base there is.
		out, code, ok := s.gitIn(ctx, dir, "ls-files", "-m", "-d", "-z")
		if !ok || code != 0 {
			return r, false
		}
		paths = splitNUL(out)
	}
	out, code, ok := s.gitIn(ctx, dir, "ls-files", "-o", "--exclude-standard", "-z")
	if !ok || code != 0 {
		return r, false
	}
	r.untracked = splitNUL(out)
	paths = append(paths, r.untracked...)
	slices.Sort(paths)
	r.changed = slices.Compact(paths)
	if oldHead != "" && r.head != "" && r.head != oldHead {
		out, code, ok := s.gitIn(ctx, dir, "diff", "--name-only", "--no-renames", "--relative", "-z", oldHead, r.head)
		switch {
		case !ok:
			return r, false
		case code != 0:
			r.lost = true // git does not know the old commit
		default:
			r.moved = splitNUL(out)
		}
	}
	return r, true
}

// baseline takes the first listing, right after the server started, so
// later listings are told against it.
func (s *server) baseline(ctx context.Context, sess session) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.syncListing(ctx, sess)
}

type watchedChange struct {
	URI  string `json:"uri"`
	Type int    `json:"type"`
}

// What is said beside an answer that may be behind.
const (
	noteUnlisted = "git could not list what changed here, so the language server may not have seen the latest changes"
	noteUntold   = "the language server could not be told of the latest changes, so it may be behind"
)

// syncListing compares the place's files that differ from HEAD with the
// last look and tells the server of what differs. It says whether it had
// to skip, with a note for the caller when that needs explaining. The
// caller holds syncMu.
func (s *server) syncListing(ctx context.Context, sess session) (behind bool, note string) {
	g, over, ok := s.listGit(ctx)
	if !ok {
		return true, noteUnlisted
	}
	if over || g.lost {
		// A fresh baseline. Over the bound the files are known by name,
		// not by content, so the next listing within the bound sends
		// each of them once; the old HEAD is kept, so that listing also
		// tells what a move of HEAD changed meanwhile. When the old HEAD
		// is gone, the new one is the baseline and the answer is behind
		// this once.
		cur := make(map[string]string, len(g.changed))
		for _, rel := range g.changed {
			cur[rel] = ""
			if !over {
				cur[rel], _ = s.hashFile(rel)
			}
		}
		heads := s.heads
		if g.lost || !s.baselined {
			heads = g.heads
		}
		s.listing, s.heads, s.baselined = cur, heads, true
		s.appeared = s.appeared || g.lost // what is new cannot be told
		if g.lost {
			return true, fmt.Sprintf("git no longer has the commit the language server was last told about (history was rewritten), so it may be behind; stopping it and starting it again gives it a fresh view (%s, then %s)", s.m.opts.StopHint, s.m.opts.StartHint)
		}
		return true, fmt.Sprintf("the place differs from its last commit in more files than the sync bound of %d, so the language server may be behind; stopping it and starting it again gives it a fresh view (%s, then %s)", s.m.opts.MaxSyncFiles, s.m.opts.StopHint, s.m.opts.StartHint)
	}
	cur := make(map[string]string, len(g.changed))
	texts := map[string][]byte{}
	for _, rel := range g.changed {
		h, t := s.hashFile(rel)
		cur[rel] = h
		texts[rel] = t
	}
	if !s.baselined {
		s.listing, s.heads, s.baselined = cur, g.heads, true
		return false, ""
	}
	now := maps.Clone(cur) // the hash of every file that may have changed
	var changed []string
	for rel, h := range cur {
		if prev, in := s.listing[rel]; !in || prev != h {
			changed = append(changed, rel)
		}
	}
	for rel, ph := range s.listing {
		if _, in := cur[rel]; in {
			continue
		}
		// Clean now: it left the listing, so look at what it holds.
		h, t := s.hashFile(rel)
		if h != ph {
			changed = append(changed, rel)
			now[rel], texts[rel] = h, t
		}
	}
	// A file that differs between the old HEAD and this one and is in
	// neither listing was clean before and is clean now, with other
	// content: a checkout or a branch switch changed it.
	var movedWatched []watchedChange
	var unsure []string // tracked files listed for the first time: new, or edited
	for _, rel := range g.moved {
		if _, in := cur[rel]; in {
			continue
		}
		if _, in := s.listing[rel]; in {
			continue
		}
		uri := fileURI(s.absPath(rel))
		if _, open := s.docs[uri]; open {
			h, t := s.hashFile(rel)
			changed = append(changed, rel)
			now[rel], texts[rel] = h, t
			continue
		}
		typ := 2
		if _, err := fs.Stat(s.m.ws.FS(), rel); errors.Is(err, fs.ErrNotExist) {
			typ = 3
		} else if s.covers(rel) {
			unsure = append(unsure, rel)
		}
		movedWatched = append(movedWatched, watchedChange{URI: uri, Type: typ})
	}
	slices.Sort(changed)

	watched := movedWatched
	for _, rel := range changed {
		uri := fileURI(s.absPath(rel))
		text := texts[rel]
		gone := now[rel] == "absent"
		if _, open := s.docs[uri]; open {
			if gone {
				s.closeDoc(ctx, sess, uri)
				watched = append(watched, watchedChange{URI: uri, Type: 3})
				continue
			}
			if text != nil {
				if err := s.syncText(ctx, sess, rel, text); err != nil {
					return true, noteUntold
				}
			}
			continue
		}
		// Gone from the place: deleted. Untracked and not in the last
		// listing: created. Otherwise changed.
		typ := 2
		_, inPrev := s.listing[rel]
		switch {
		case gone:
			typ = 3
		case g.untracked[rel] && !inPrev:
			typ = 1
		}
		// before is "" for a file not listed, or listed past the sync
		// bound by name alone.
		switch before := s.listing[rel]; {
		case gone || !s.covers(rel):
		case before == "absent" || before == "" && g.untracked[rel]:
			s.appeared = true
		case before == "":
			unsure = append(unsure, rel)
		}
		watched = append(watched, watchedChange{URI: uri, Type: typ})
	}
	if len(watched) > 0 {
		if err := sess.conn.Notify(ctx, "workspace/didChangeWatchedFiles", map[string]any{"changes": watched}); err != nil {
			return true, noteUntold
		}
		s.told = true
	}
	s.appeared = s.appeared || s.pair.Pyright && s.pyAdded(ctx, s.heads, unsure)
	s.listing, s.heads = cur, g.heads
	if s.repos.missed {
		return true, noteUnlisted
	}
	return false, ""
}
