package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// A Diagnostic is one problem a server reports in a file.
type Diagnostic struct {
	// File is relative to the workspace root, or absolute when Outside.
	File      string `json:"file"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"endLine"`
	EndColumn int    `json:"endColumn"`
	// Severity is "error", "warning", "information", "hint" or
	// "unknown".
	Severity string `json:"severity"`
	Source   string `json:"source,omitempty"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
}

// An Unsettled file is one the server has not answered for since its
// last change was sent.
type Unsettled struct {
	File string `json:"file"`
	// Version is the version of the file last sent to the server, zero
	// for a file that was never sent to it.
	Version int `json:"version"`
	// Known is how many diagnostics the server last gave for the file;
	// they may be about an older version.
	Known int `json:"known"`
}

// DiagnosticsResult answers Diagnostics.
type DiagnosticsResult struct {
	Meta
	// Diagnostics are ordered errors first, then by file and line.
	Diagnostics []Diagnostic `json:"diagnostics"`
	// Total counts the diagnostics the servers hold, before any cut.
	Total int `json:"total"`
	// Omitted counts those a bound cut from the list.
	Omitted int `json:"omitted,omitempty"`
	// NotKept counts diagnostics the client dropped on arrival, past
	// its bound on diagnostics kept for one file (the least severe go
	// first). They are in neither Total nor the list.
	NotKept int `json:"notKept,omitempty"`
	// FilesNotKept counts publishes dropped for files past the bound on
	// files kept: the server reported more files than are kept.
	FilesNotKept int `json:"filesNotKept,omitempty"`
	// Settled is true when the server answered for every file changed;
	// when false the list is not final and Unsettled says which files. A
	// server that pushes must also have been seen to look at what changed in
	// files it was not sent: gopls is asked to report its diagnosing, and is
	// waited for until what it began has ended. One that reports none is not
	// waited for: one file is settled by its answer for that file's own last
	// text, and what another file's change does to it is not known; the list of
	// every file is not settled until the settle bound has passed since the
	// last change the server was told of. Nothing is settled while gopls shows
	// errors in the go.mod or go.work of the pair's directory, or says it cannot
	// load the workspace and shows none in another module's, which it may then
	// be saying it of (where it shows and says nothing, as with GOFLAGS that go
	// rejects, it is not noticed).
	// Message says why, with Unsettled empty.
	// With no file named it is false too when any ready server gave no
	// answer, as one still loading does: its diagnostics are not in the
	// list, and Message says why.
	// A server that publishes without versions cannot say which content
	// a publish is for, so for it any publish after the send counts as
	// the answer, and it may be for the old content. For a pair with
	// AwaitQuiescent nothing is settled until the server has loaded, and a
	// server that offers pull diagnostics is asked for them. Settled says
	// that the server answered for the version sent, not that it could see
	// every problem in it: a warning or an error in Message limits what a
	// settled list, an empty one too, proves.
	Settled   bool        `json:"settled"`
	Unsettled []Unsettled `json:"unsettled,omitempty"`
	// UnsettledOmitted counts the unsettled files a bound cut from
	// Unsettled.
	UnsettledOmitted int `json:"unsettledOmitted,omitempty"`
}

var severityWords = [...]string{1: "error", 2: "warning", 3: "information", 4: "hint"}

func severityOf(n int) (rank int, word string) {
	if n >= 1 && n < len(severityWords) {
		return n, severityWords[n]
	}
	return 5, "unknown"
}

func codeText(raw json.RawMessage) string {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return string(raw)
}

const maxDiagnosticMessageBytes = 2000

type serverDiagnostics struct {
	list         []Diagnostic // sorted and cut to the result bounds
	ranks        []int
	total        int
	notKept      int
	filesDropped int
	unsettled    []Unsettled
	// unseen is set when the server was not seen to have looked at every
	// change, or could not load what it looks at, which no file's version
	// says.
	unseen bool
}

// Diagnostics returns what the servers report. With a file it asks the
// server that covers it (starting it when allowed), tells it of the
// changes in the place and waits, within the settle bound, for it to have
// diagnosed them and for its answer for the versions just sent. With no file
// it asks every ready server about every document it holds; a server that is pulled from is
// asked about every file changed since the last commit too, whether or not
// a query has named it, and says in Message when that cannot be told or
// there is nothing to look at. A file the server has not
// answered for is listed in Unsettled, with what is known, and Settled
// is false: the list is never given as final when it is not.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) Diagnostics(ctx context.Context, file string) (DiagnosticsResult, error) {
	res := DiagnosticsResult{Diagnostics: []Diagnostic{}}
	// What each server gave, by its place: servers may be asked at the
	// same time.
	servers := m.list()
	// A file's one part has a place even when its pair is added meanwhile.
	parts := make([]*serverDiagnostics, max(len(servers), 1))
	missed := make([]bool, len(servers)) // asked, and gave no answer
	// collect writes to part when it succeeds. A query's body may run
	// twice, so what is there counts only if the query was answered.
	collect := func(ctx context.Context, q *asked, only string, part *serverDiagnostics) error {
		var uris []string
		if only != "" {
			uris = []string{fileURI(q.s.absPath(only))}
		}
		var pulled map[string]*published
		var open []string
		seen := true
		if l := q.sess.load; q.sess.ts != nil || l != nil && l.pullsDiagnostics() {
			var past []string
			if only == "" {
				uris, past = q.lookAt()
			}
			// A server pushes within the settle bound what it was pulled
			// for. tsserver is asked, and answers when it has looked, so
			// it has the query's bound.
			report, bound := q.s.documentReport(q.sess), q.s.m.opts.SettleTimeout
			if q.sess.ts != nil {
				report, bound = q.s.tsReport(q.sess, func(note string) {
					if !strings.Contains(q.meta.Message, note) {
						q.meta.Message = beside(q.meta.Message, note)
					}
				}), q.s.m.opts.QueryTimeout
			}
			var err error
			if pulled, open, err = q.s.pull(ctx, q.sess, uris, q.again, bound, report); err != nil {
				return err
			}
			open = append(open, past...)
		} else {
			if only == "" {
				uris = q.s.syncedDocs()
			}
			bctx, cancel := q.s.m.withBound(ctx, q.s.m.opts.SettleTimeout)
			defer cancel()
			// A file's own answer says nothing of what changed beside it, so
			// the server's diagnosing is waited for there too.
			seen = q.s.diagnosed(bctx, q.sess, only == "")
			open = q.s.waitSettled(bctx, q.sess, uris)
			if !seen {
				q.meta.Message = beside(q.meta.Message, q.s.describe()+" has not said that it looked at every change, so the list may be from before one")
			}
		}
		*part = q.s.gather(only, open, pulled)
		why := ""
		if q.s.pair.reportsDiagnosing() {
			if why = q.s.notLoaded(q.sess); why != "" {
				q.meta.Message = beside(q.meta.Message, q.s.describe()+" "+why)
			}
		}
		part.unseen = !seen || why != ""
		q.doubtful = true // whatever it holds, problems may be missing
		return nil
	}
	run := func(i int, only string, ask func(fn func(context.Context, *asked) error) (Meta, error)) (Meta, error) {
		var part serverDiagnostics
		meta, err := ask(func(ctx context.Context, q *asked) error { return collect(ctx, q, only, &part) })
		if meta.Answered {
			parts[i] = &part
		} else if i < len(missed) {
			missed[i] = true
		}
		return meta, err
	}
	var meta Meta
	var err error
	if file != "" {
		meta, err = run(0, file, func(fn func(context.Context, *asked) error) (Meta, error) {
			return m.ask(ctx, file, fn)
		})
	} else {
		meta, err = m.acrossReady(ctx, servers, func(i int, s *server, noWait bool) (Meta, error) {
			return run(i, "", func(fn func(context.Context, *asked) error) (Meta, error) {
				return m.askServer(ctx, s, "", noWait, fn)
			})
		})
	}
	res.Meta = meta
	if err != nil {
		return res, err
	}
	var all []Diagnostic
	var ranks []int
	var unseen bool
	for _, p := range parts {
		if p == nil {
			continue
		}
		all = append(all, p.list...)
		ranks = append(ranks, p.ranks...)
		res.Total += p.total
		res.NotKept += p.notKept
		res.FilesNotKept += p.filesDropped
		res.Unsettled = append(res.Unsettled, p.unsettled...)
		unseen = unseen || p.unseen
	}
	res.Settled = meta.Answered && !unseen && len(res.Unsettled) == 0 && !slices.Contains(missed, true)
	idx := make([]int, len(all))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		if ranks[a] != ranks[b] {
			return ranks[a] - ranks[b]
		}
		if all[a].File != all[b].File {
			return strings.Compare(all[a].File, all[b].File)
		}
		if all[a].Line != all[b].Line {
			return all[a].Line - all[b].Line
		}
		return all[a].Column - all[b].Column
	})
	perFile := map[string]int{}
	for _, i := range idx {
		d := all[i]
		if perFile[d.File] >= m.opts.MaxDiagnosticsPerFile || len(res.Diagnostics) >= m.opts.MaxDiagnostics {
			continue
		}
		perFile[d.File]++
		res.Diagnostics = append(res.Diagnostics, d)
	}
	res.Omitted = res.Total - len(res.Diagnostics)
	if res.Omitted > 0 || res.NotKept > 0 || res.FilesNotKept > 0 {
		res.Truncated = true
	}
	res.More = res.Omitted + res.NotKept
	if res.FilesNotKept > 0 && res.Message == "" {
		res.Message = "the server reported more files than are kept"
	}
	slices.SortFunc(res.Unsettled, func(a, b Unsettled) int { return strings.Compare(a.File, b.File) })
	if over := len(res.Unsettled) - m.opts.MaxUnsettled; over > 0 {
		res.Unsettled = res.Unsettled[:m.opts.MaxUnsettled]
		res.UnsettledOmitted = over
		res.Truncated = true
	}
	res.explain()
	return res, nil
}

// syncedDocs lists the documents the server holds open.
func (s *server) syncedDocs() []string {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	out := make([]string, 0, len(s.docs))
	for u := range s.docs {
		out = append(out, u)
	}
	return out
}

// toPull lists what diagnostics with no file asks for of a server that is
// pulled from, which answers for a file it does not hold open: first the
// files the sync knows as changed since the last commit that the pair
// covers, deleted ones left out, since they are the likeliest to be broken,
// and then the other documents it holds, each in the order of their names.
// known is false when the sync cannot tell what changed, as without git.
func (s *server) toPull() (uris []string, known bool) {
	// What the sync knows is copied, so that no other query's sync waits
	// while files are looked at.
	s.syncMu.Lock()
	listing := maps.Clone(s.listing)
	docs := slices.Sorted(maps.Keys(s.docs))
	known = s.baselined
	s.syncMu.Unlock()
	listed := map[string]bool{}
	for rel, hash := range listing {
		if hash == "absent" || !s.covers(rel) {
			continue
		}
		if hash == "" { // listed past the sync bound, by name alone
			if _, err := fs.Stat(s.m.ws.FS(), rel); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		uri := fileURI(s.absPath(rel))
		listed[uri] = true
		uris = append(uris, uri)
	}
	slices.Sort(uris)
	for _, uri := range docs {
		if !listed[uri] {
			uris = append(uris, uri)
		}
	}
	return uris, known
}

// lookAt is toPull within the bound on files kept for one server, which is
// as many as one answer can be about. past are the files left out, which
// are unsettled. It says on the answer what a reader
// could not tell from the list: that nothing or not all was looked at.
func (q *asked) lookAt() (uris, past []string) {
	uris, known := q.s.toPull()
	note := func(format string, args ...any) {
		q.meta.Message = beside(q.meta.Message, q.s.describe()+" "+fmt.Sprintf(format, args...))
	}
	switch {
	case !known && len(uris) == 0:
		note("could not tell which files changed (no git here, or git did not answer) and no query has named one, so it looked at no file")
	case !known:
		note("could not tell which files changed (no git here, or git did not answer), so it looked only at the files earlier queries named")
	case len(uris) == 0:
		note("looked at no file: none it covers has changed since the last commit and no query has named one")
	}
	bound := q.s.m.opts.MaxFilesKept
	if len(uris) <= bound {
		return uris, nil
	}
	uris, past = uris[:bound], uris[bound:]
	q.meta.Truncated = true
	note("looks at no more than %d files at once and left %d unsettled", bound, len(past))
	return uris, past
}

// A reportFunc asks a server for the diagnostics of one document. full is
// false when the answer gives nothing to hold on to.
type reportFunc func(ctx context.Context, uri string) (items []rawDiagnostic, full bool, err error)

// documentReport asks through textDocument/diagnostic.
func (s *server) documentReport(sess session) reportFunc {
	return func(ctx context.Context, uri string) ([]rawDiagnostic, bool, error) {
		var report struct {
			Kind  string          `json:"kind"`
			Items []rawDiagnostic `json:"items"`
		}
		err := sess.conn.Call(ctx, "textDocument/diagnostic", map[string]any{
			"textDocument": map[string]any{"uri": uri},
		}, &report)
		return report.Items, report.Kind == "full", err
	}
}

// pull asks the server for the diagnostics of each document with report,
// within bound. Such an answer is about the content last sent, which a
// publish need not be: a server that publishes only what changed sends
// nothing after an edit that leaves the diagnostics as they were. open
// names the documents the server failed for, and those bound or
// the query's own left unasked or unanswered. An error is one that is
// about more than the document: the server gave the question up, so it is
// asked again, or it ended, or the caller stopped waiting. On the second
// try, again, a document given up once more is only that one left open,
// unless no document was answered: what is known of the others is not
// thrown away for it.
func (s *server) pull(ctx context.Context, sess session, uris []string, again bool, bound time.Duration, report reportFunc) (got map[string]*published, open []string, err error) {
	bctx, cancel := s.m.withBound(ctx, bound)
	defer cancel()
	got = map[string]*published{}
	var gaveUp error
	for i, u := range uris {
		found, full, err := report(bctx, u)
		switch {
		case superseded(err) && again:
			gaveUp = err
			open = append(open, u)
		case superseded(err) || errors.Is(err, jsonrpc.ErrEnded):
			return nil, nil, err
		case err != nil && timedOut(bctx): // its cause is the caller's when the caller ended it
			open = append(open, uris[i:]...)
			if gaveUp != nil && len(got) == 0 {
				return nil, nil, gaveUp
			}
			return got, open, nil
		case err != nil && ctx.Err() != nil:
			return nil, nil, err
		case err != nil: // this document's alone
			open = append(open, u)
		case !full: // nothing was given to hold on to
			open = append(open, u)
		default:
			items, cut := s.bounded(found)
			got[u] = &published{items: items, cut: cut}
		}
	}
	if gaveUp != nil && len(got) == 0 {
		return nil, nil, gaveUp
	}
	return got, open, nil
}

// gather reads the stored diagnostics: those of one file, or of every
// document the server has published for, with what was pulled in place of
// what was published. open names the uris the server has not answered
// for. It orders and cuts to the result bounds from
// what the server sent, by name and position, before it reads any file
// for line text, so only the files that survive the cut are read.
func (s *server) gather(only string, open []string, pulled map[string]*published) serverDiagnostics {
	var out serverDiagnostics
	root := s.m.ws.Root()
	type candidate struct {
		uri, name string
		rank      int
		d         rawDiagnostic
	}
	var cands []candidate
	var unsettled []Unsettled
	s.dmu.Lock()
	add := func(uri string, p *published) {
		abs, _ := uriPath(uri)
		name, _ := placeFile(root, abs)
		out.notKept += p.cut
		for _, d := range p.items {
			rank, _ := severityOf(d.Severity)
			cands = append(cands, candidate{uri, name, rank, d})
		}
	}
	if only != "" {
		uri := fileURI(s.absPath(only))
		p := pulled[uri]
		if p == nil {
			p = s.diags[uri]
		}
		if p != nil {
			add(uri, p)
		}
	} else {
		for uri, p := range s.diags {
			if pulled[uri] == nil {
				add(uri, p)
			}
		}
		for uri, p := range pulled {
			add(uri, p)
		}
	}
	for _, u := range open {
		known := 0
		if p := s.diags[u]; p != nil {
			known = len(p.items)
		}
		abs, _ := uriPath(u)
		name, _ := placeFile(root, abs)
		unsettled = append(unsettled, Unsettled{File: name, Version: s.want[u].version, Known: known})
	}
	out.filesDropped = s.filesDropped
	s.dmu.Unlock()
	out.unsettled = unsettled
	out.total = len(cands)

	slices.SortStableFunc(cands, func(a, b candidate) int {
		if a.rank != b.rank {
			return a.rank - b.rank
		}
		if a.name != b.name {
			return strings.Compare(a.name, b.name)
		}
		if a.d.Range.Start.Line != b.d.Range.Start.Line {
			return a.d.Range.Start.Line - b.d.Range.Start.Line
		}
		return a.d.Range.Start.Character - b.d.Range.Start.Character
	})
	perFile := map[string]int{}
	var kept []candidate
	for _, c := range cands {
		if len(kept) >= s.m.opts.MaxDiagnostics || perFile[c.name] >= s.m.opts.MaxDiagnosticsPerFile {
			continue
		}
		perFile[c.name]++
		kept = append(kept, c)
	}

	f := &files{s: s}
	for _, c := range kept {
		_, _, lines := f.resolve(c.uri)
		d := c.d
		_, word := severityOf(d.Severity)
		msg := d.Message // clipped when it arrived
		out.list = append(out.list, Diagnostic{
			File:      c.name,
			Line:      d.Range.Start.Line + 1,
			Column:    column(lines, d.Range.Start.Line, d.Range.Start.Character),
			EndLine:   d.Range.End.Line + 1,
			EndColumn: column(lines, d.Range.End.Line, d.Range.End.Character),
			Severity:  word,
			Source:    d.Source,
			Code:      codeText(d.Code),
			Message:   msg,
		})
		out.ranks = append(out.ranks, c.rank)
	}
	return out
}
