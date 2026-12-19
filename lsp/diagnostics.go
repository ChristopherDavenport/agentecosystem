package lsp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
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
	Outside  bool   `json:"outside,omitempty"`
}

// An Unsettled file is one the server has not answered for since its
// last change was sent.
type Unsettled struct {
	File string `json:"file"`
	// Version is the version of the file last sent to the server.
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
	// Settled is true when the server answered for every file changed;
	// when false the list is not final and Unsettled says which files.
	Settled   bool        `json:"settled"`
	Unsettled []Unsettled `json:"unsettled,omitempty"`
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
	list      []Diagnostic
	ranks     []int
	total     int
	unsettled []Unsettled
}

// Diagnostics returns what the servers report. With a file it asks the
// server that covers it (starting it when allowed), tells it of the
// changes in the place and waits, within the settle bound, for its
// answer for the versions just sent. With no file it asks every ready
// server about every document it holds. A file the server has not
// answered for is listed in Unsettled, with what is known, and Settled
// is false: the list is never given as final when it is not.
func (m *Manager) Diagnostics(ctx context.Context, file string) (DiagnosticsResult, error) {
	res := DiagnosticsResult{Diagnostics: []Diagnostic{}}
	var parts []serverDiagnostics
	collect := func(ctx context.Context, q *asked, only string) error {
		uris := q.s.syncedDocs()
		if only != "" {
			uris = []string{fileURI(q.s.absPath(only))}
		}
		open := q.s.waitSettled(ctx, q.sess, uris)
		parts = append(parts, q.s.gather(only, open))
		return nil
	}
	var meta Meta
	var err error
	if file != "" {
		meta, err = m.ask(ctx, file, func(ctx context.Context, q *asked) error { return collect(ctx, q, file) })
	} else {
		meta, err = m.acrossReady(ctx, func(s *server) (Meta, error) {
			return m.askServer(ctx, s, "", func(ctx context.Context, q *asked) error { return collect(ctx, q, "") })
		})
	}
	res.Meta = meta
	if err != nil {
		return res, err
	}
	var all []Diagnostic
	var ranks []int
	for _, p := range parts {
		all = append(all, p.list...)
		ranks = append(ranks, p.ranks...)
		res.Total += p.total
		res.Unsettled = append(res.Unsettled, p.unsettled...)
	}
	res.Settled = meta.Answered && len(res.Unsettled) == 0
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
			res.Omitted++
			continue
		}
		perFile[d.File]++
		res.Diagnostics = append(res.Diagnostics, d)
	}
	if res.Omitted > 0 {
		res.Truncated = true
	}
	slices.SortFunc(res.Unsettled, func(a, b Unsettled) int { return strings.Compare(a.File, b.File) })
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

// gather reads the stored diagnostics: those of one file, or of every
// document the server has published for. open names the uris the server
// has not answered for.
func (s *server) gather(only string, open []string) serverDiagnostics {
	var out serverDiagnostics
	f := &files{s: s}
	type held struct {
		uri   string
		items []rawDiagnostic
	}
	var docs []held
	var unsettled []Unsettled
	s.dmu.Lock()
	if only != "" {
		uri := fileURI(s.absPath(only))
		if p := s.diags[uri]; p != nil {
			docs = append(docs, held{uri, p.items})
		}
	} else {
		for uri, p := range s.diags {
			docs = append(docs, held{uri, p.items})
		}
	}
	for _, u := range open {
		known := 0
		if p := s.diags[u]; p != nil {
			known = len(p.items)
		}
		unsettled = append(unsettled, Unsettled{File: u, Version: s.want[u].version, Known: known})
	}
	s.dmu.Unlock()

	for i := range unsettled {
		unsettled[i].File, _, _ = f.resolve(unsettled[i].File)
	}
	out.unsettled = unsettled
	for _, h := range docs {
		name, outside, lines := f.resolve(h.uri)
		for _, d := range h.items {
			out.total++
			rank, word := severityOf(d.Severity)
			msg, cut := clipBytes(d.Message, maxDiagnosticMessageBytes)
			if cut {
				msg += "..."
			}
			out.list = append(out.list, Diagnostic{
				File:      name,
				Line:      d.Range.Start.Line + 1,
				Column:    column(lines, d.Range.Start.Line, d.Range.Start.Character),
				EndLine:   d.Range.End.Line + 1,
				EndColumn: column(lines, d.Range.End.Line, d.Range.End.Character),
				Severity:  word,
				Source:    d.Source,
				Code:      codeText(d.Code),
				Message:   msg,
				Outside:   outside,
			})
			out.ranks = append(out.ranks, rank)
		}
	}
	return out
}
