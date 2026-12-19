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

	"github.com/ChristopherDavenport/agentworkspace"
)

// A published is the latest publishDiagnostics for one document.
type published struct {
	version *int
	seq     int
	items   []rawDiagnostic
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
		s.dmu.Lock()
		s.pubSeq++
		s.diags[p.URI] = &published{version: p.Version, seq: s.pubSeq, items: p.Diagnostics}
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
func (s *server) prepare(ctx context.Context, sess session, file string) (behind bool, err error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	behind = s.syncListing(ctx, sess)
	if file != "" {
		if err := s.openDoc(ctx, sess, file); err != nil {
			return behind, err
		}
	}
	return behind, nil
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
	d, open := s.docs[uri]
	switch {
	case !open:
		d = &document{version: 1, hash: hash}
		s.noteSent(uri, d.version)
		if err := sess.conn.Notify(ctx, "textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": s.pair.LanguageID,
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

func (s *server) noteSent(uri string, version int) {
	s.dmu.Lock()
	s.want[uri] = wanted{version: version, seq: s.pubSeq}
	s.dmu.Unlock()
}

// listChanged asks the place which files differ from the last commit or
// are not tracked. It returns false when the listing could not be had.
func (s *server) listChanged(ctx context.Context) ([]string, bool) {
	opts := s.m.opts
	bctx, cancel := s.m.withBound(ctx, opts.SyncTimeout)
	defer cancel()
	out, err := s.m.ws.Exec(bctx, agentworkspace.Command{
		Args:    []string{"git", "ls-files", "-m", "-o", "-d", "--exclude-standard", "-z"},
		Dir:     s.pair.Dir,
		Timeout: opts.SyncTimeout,
	})
	if err != nil || out == nil || out.ExitCode != 0 || out.TimedOut {
		return nil, false
	}
	var paths []string
	for _, p := range bytes.Split(out.Stdout, []byte{0}) {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) > opts.MaxSyncFiles {
		return nil, false
	}
	return paths, true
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

// syncListing compares the place's list of changed files with the last
// one and tells the server of what differs. It says whether it had to
// skip. The caller holds syncMu.
func (s *server) syncListing(ctx context.Context, sess session) (behind bool) {
	paths, ok := s.listChanged(ctx)
	if !ok {
		return true
	}
	cur := make(map[string]string, len(paths))
	texts := map[string][]byte{}
	for _, p := range paths {
		rel := path.Join(s.pair.Dir, p)
		h, t := s.hashFile(rel)
		cur[rel] = h
		texts[rel] = t
	}
	if !s.baselined {
		s.listing, s.baselined = cur, true
		return false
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
	slices.Sort(changed)

	var watched []watchedChange
	for _, rel := range changed {
		uri := fileURI(s.absPath(rel))
		text := texts[rel]
		gone := now[rel] == "absent"
		if _, open := s.docs[uri]; open {
			if gone {
				_ = sess.conn.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": uri}})
				delete(s.docs, uri)
				s.dmu.Lock()
				delete(s.want, uri)
				s.dmu.Unlock()
				watched = append(watched, watchedChange{URI: uri, Type: 3})
				continue
			}
			if text != nil {
				if err := s.syncText(ctx, sess, rel, text); err != nil {
					return true
				}
			}
			continue
		}
		typ := 2
		if gone {
			typ = 3
		}
		watched = append(watched, watchedChange{URI: uri, Type: typ})
	}
	if len(watched) > 0 {
		if err := sess.conn.Notify(ctx, "workspace/didChangeWatchedFiles", map[string]any{"changes": watched}); err != nil {
			return true
		}
	}
	s.listing = cur
	return false
}
