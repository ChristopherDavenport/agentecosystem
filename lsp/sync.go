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

	"github.com/ChristopherDavenport/agentworkspace"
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

// A gitState is what the place's git says about the working tree.
type gitState struct {
	head    string   // HEAD's object id, empty with no commits
	changed []string // the tree against HEAD (staged changes included) and untracked files, relative to the pair's Dir
	moved   []string // the files that differ between the last HEAD and this one, relative to the pair's Dir
	// untracked are the changed files git does not know yet.
	untracked map[string]bool
	// lost is true when HEAD moved and git no longer has the last HEAD,
	// as after rewritten history or a gc, so what moved cannot be told.
	lost bool
}

// git runs git in the pair's directory through the place. ok is false
// when it could not be run or timed out.
func (s *server) git(ctx context.Context, args ...string) (out []byte, code int, ok bool) {
	o, err := s.m.ws.Exec(ctx, agentworkspace.Command{
		Args:    append([]string{"git"}, args...),
		Dir:     s.pair.Dir,
		Timeout: s.m.opts.SyncTimeout,
	})
	if err != nil || o == nil || o.TimedOut {
		return nil, 0, false
	}
	return o.Stdout, o.ExitCode, true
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

// listGit asks the place which files differ from HEAD, with the staged
// ones, which are not yet untracked ones, and which differ between
// oldHead and HEAD when HEAD moved. It returns ok false when git cannot
// say (no git, not a repository, a timeout) and over true when the
// answer names more files than the sync bound.
//
// Files git ignores are never listed: ignored generated files stay
// unseen by the sync.
func (s *server) listGit(ctx context.Context, oldHead string) (g gitState, over, ok bool) {
	bctx, cancel := s.m.withBound(ctx, s.m.opts.SyncTimeout)
	defer cancel()
	if out, code, ok := s.git(bctx, "rev-parse", "--is-inside-work-tree"); !ok || code != 0 || strings.TrimSpace(string(out)) != "true" {
		return g, false, false
	}
	if out, code, ok := s.git(bctx, "rev-parse", "--verify", "-q", "HEAD"); ok && code == 0 {
		g.head = strings.TrimSpace(string(out))
	} else if !ok {
		return g, false, false
	}
	var paths []string
	if g.head != "" {
		out, code, ok := s.git(bctx, "diff", "--name-only", "--no-renames", "--relative", "-z", "HEAD")
		if !ok || code != 0 {
			return g, false, false
		}
		paths = splitNUL(out)
	} else {
		// No commits: the index is the best base there is.
		out, code, ok := s.git(bctx, "ls-files", "-m", "-d", "-z")
		if !ok || code != 0 {
			return g, false, false
		}
		paths = splitNUL(out)
	}
	out, code, ok := s.git(bctx, "ls-files", "-o", "--exclude-standard", "-z")
	if !ok || code != 0 {
		return g, false, false
	}
	g.untracked = map[string]bool{}
	for _, p := range splitNUL(out) {
		g.untracked[p] = true
		paths = append(paths, p)
	}
	slices.Sort(paths)
	g.changed = slices.Compact(paths)
	if oldHead != "" && g.head != "" && g.head != oldHead {
		out, code, ok := s.git(bctx, "diff", "--name-only", "--no-renames", "--relative", "-z", oldHead, g.head)
		switch {
		case !ok:
			return g, false, false
		case code != 0:
			g.lost = true // git does not know the old commit
		default:
			g.moved = splitNUL(out)
		}
	}
	if len(g.changed)+len(g.moved) > s.m.opts.MaxSyncFiles {
		return g, true, true
	}
	return g, false, true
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
	g, over, ok := s.listGit(ctx, s.head)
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
		for _, p := range g.changed {
			rel := path.Join(s.pair.Dir, p)
			cur[rel] = ""
			if !over {
				cur[rel], _ = s.hashFile(rel)
			}
		}
		head := s.head
		if g.lost || !s.baselined {
			head = g.head
		}
		s.listing, s.head, s.baselined = cur, head, true
		s.appeared = s.appeared || g.lost // what is new cannot be told
		if g.lost {
			return true, fmt.Sprintf("git no longer has the commit the language server was last told about (history was rewritten), so it may be behind; stopping it and starting it again gives it a fresh view (%s, then %s)", s.m.opts.StopHint, s.m.opts.StartHint)
		}
		return true, fmt.Sprintf("the place differs from its last commit in more files than the sync bound of %d, so the language server may be behind; stopping it and starting it again gives it a fresh view (%s, then %s)", s.m.opts.MaxSyncFiles, s.m.opts.StopHint, s.m.opts.StartHint)
	}
	cur := make(map[string]string, len(g.changed))
	texts := map[string][]byte{}
	for _, p := range g.changed {
		rel := path.Join(s.pair.Dir, p)
		h, t := s.hashFile(rel)
		cur[rel] = h
		texts[rel] = t
	}
	if !s.baselined {
		s.listing, s.head, s.baselined = cur, g.head, true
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
	untracked := make(map[string]bool, len(g.untracked))
	for p := range g.untracked {
		untracked[path.Join(s.pair.Dir, p)] = true
	}
	var movedWatched []watchedChange
	var unsure []string // tracked files listed for the first time: new, or edited
	for _, p := range g.moved {
		rel := path.Join(s.pair.Dir, p)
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
		case untracked[rel] && !inPrev:
			typ = 1
		}
		// before is "" for a file not listed, or listed past the sync
		// bound by name alone.
		switch before := s.listing[rel]; {
		case gone || !s.covers(rel):
		case before == "absent" || before == "" && untracked[rel]:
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
	}
	s.appeared = s.appeared || s.pair.Pyright && s.pyAdded(ctx, s.head, unsure)
	s.listing, s.head = cur, g.head
	return false, ""
}
