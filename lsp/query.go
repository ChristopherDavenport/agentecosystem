package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// A Position names a place in a file: a line and either a column or a
// symbol on the line.
type Position struct {
	// File is relative to the workspace root.
	File string `json:"file"`
	// Line is 1-based.
	Line int `json:"line"`
	// Column is 1-based and counts characters (runes), not bytes or
	// UTF-16 units. Zero when Symbol is given.
	Column int `json:"column,omitempty"`
	// Symbol is text to find on the line; the position is where it
	// starts.
	Symbol string `json:"symbol,omitempty"`
	// Occurrence says which occurrence of Symbol on the line, 1-based;
	// zero is the first.
	Occurrence int `json:"occurrence,omitempty"`
}

// A Location is a range in a file of the place.
type Location struct {
	// File is relative to the workspace root, or absolute when Outside.
	File string `json:"file"`
	// Line and Column start the range, 1-based, the column in
	// characters. For an Outside file, which the place does not let the
	// package read, the column is the server's UTF-16 offset plus one.
	Line      int `json:"line"`
	Column    int `json:"column"`
	EndLine   int `json:"endLine"`
	EndColumn int `json:"endColumn"`
	// Text is the first line of the range, clipped.
	Text    string `json:"text,omitempty"`
	Outside bool   `json:"outside,omitempty"`
}

// LocationsResult answers Definition and References.
type LocationsResult struct {
	Meta
	Locations []Location `json:"locations"`
}

// HoverResult answers Hover.
type HoverResult struct {
	Meta
	// Text is what the server says about the position, clipped; empty
	// when it says nothing.
	Text string `json:"text"`
}

// A Symbol is one named thing in a file or the workspace.
type Symbol struct {
	Name string `json:"name"`
	// Kind is the symbol kind as a word: "function", "struct" and so on.
	Kind      string `json:"kind"`
	Detail    string `json:"detail,omitempty"`
	Container string `json:"container,omitempty"`
	File      string `json:"file"`
	// Line is 1-based; 0 when the server gave no range.
	Line    int  `json:"line"`
	Column  int  `json:"column,omitempty"`
	Outside bool `json:"outside,omitempty"`
}

// SymbolsResult answers Symbols and WorkspaceSymbols.
type SymbolsResult struct {
	Meta
	Symbols []Symbol `json:"symbols"`
}

// An Edit replaces a range of a file with NewText.
type Edit struct {
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"endLine"`
	EndColumn int    `json:"endColumn"`
	NewText   string `json:"newText"`
	// NewTextCut is true when NewText was clipped to the bound.
	NewTextCut bool `json:"newTextCut,omitempty"`
	// OldLine is the text of the first line of the range as it is now.
	OldLine string `json:"oldLine,omitempty"`
}

// FileEdits are the edits to one file, in order.
type FileEdits struct {
	File    string `json:"file"`
	Outside bool   `json:"outside,omitempty"`
	Edits   []Edit `json:"edits"`
}

// RenameResult answers Rename. Nothing is applied.
type RenameResult struct {
	Meta
	Files []FileEdits `json:"files"`
	// Unsupported lists the resource operations (create, rename and
	// delete of files) the server asked for, which are not given as
	// edits and are not applied.
	Unsupported []string `json:"unsupported,omitempty"`
}

// position converts a Position to the server's, from the file's current
// text.
func (q *asked) position(p Position) (rawPosition, error) {
	text, err := q.s.readFile(p.File)
	if err != nil {
		return rawPosition{}, &notAnswered{state: StateReady, msg: fmt.Sprintf("cannot read %s: %v", p.File, err)}
	}
	lines := splitLines(string(text))
	if p.Line < 1 || p.Line > len(lines) {
		return rawPosition{}, &notAnswered{state: StateReady, msg: fmt.Sprintf("%s has %d lines; line %d is not one of them", p.File, len(lines), p.Line)}
	}
	line := lines[p.Line-1]
	col := p.Column
	if p.Symbol != "" {
		col, err = symbolColumn(line, p.Symbol, p.Occurrence)
		if err != nil {
			return rawPosition{}, &notAnswered{state: StateReady, msg: fmt.Sprintf("%s line %d: %v", p.File, p.Line, err)}
		}
	} else if col == 0 {
		return rawPosition{}, &notAnswered{state: StateReady, msg: "give a column or a symbol"}
	}
	units, err := utf16Offset(line, col)
	if err != nil {
		return rawPosition{}, &notAnswered{state: StateReady, msg: fmt.Sprintf("%s line %d: %v", p.File, p.Line, err)}
	}
	return rawPosition{Line: p.Line - 1, Character: units}, nil
}

// files reads and caches the lines of files while one answer is built.
type files struct {
	s     *server
	lines map[string][]string
}

func (f *files) get(rel string) []string {
	if l, ok := f.lines[rel]; ok {
		return l
	}
	var lines []string
	if b, err := f.s.readFile(rel); err == nil {
		lines = splitLines(string(b))
	}
	if f.lines == nil {
		f.lines = map[string][]string{}
	}
	f.lines[rel] = lines
	return lines
}

// nameOf names a URI as the place does, without reading anything. A URI
// that is not a file URI is given as it is, clipped, and counts as
// outside.
func (f *files) nameOf(uri string) (name string, outside bool) {
	abs, ok := uriPath(uri)
	if !ok {
		name, _ = clipBytes(uri, 200)
		return name, true
	}
	name, outside = placeFile(f.s.m.ws.Root(), abs)
	if !outside && f.s.pair.TSServer {
		f.s.tsNote(name) // answered about, so compared from now on
	}
	return name, outside
}

// resolve names a URI as the place does and gives the lines of the file
// when it is inside the place and readable.
func (f *files) resolve(uri string) (name string, outside bool, lines []string) {
	name, outside = f.nameOf(uri)
	if !outside {
		lines = f.get(name)
	}
	return name, outside, lines
}

// column converts a UTF-16 character offset to a 1-based column on a
// line of lines, or the raw offset plus one when the line is not known.
func column(lines []string, line, chars int) int {
	if line >= 0 && line < len(lines) {
		return runeColumn(lines[line], chars)
	}
	return chars + 1
}

func (f *files) lineText(lines []string, line int) string {
	if line < 0 || line >= len(lines) {
		return ""
	}
	t, _ := clipBytes(strings.TrimRight(lines[line], "\r"), f.s.m.opts.MaxLineBytes)
	return t
}

func (f *files) location(uri string, r rawRange) Location {
	name, outside, lines := f.resolve(uri)
	return Location{
		File:      name,
		Line:      r.Start.Line + 1,
		Column:    column(lines, r.Start.Line, r.Start.Character),
		EndLine:   r.End.Line + 1,
		EndColumn: column(lines, r.End.Line, r.End.Character),
		Text:      f.lineText(lines, r.Start.Line),
		Outside:   outside,
	}
}

type rawLocation struct {
	URI   string    `json:"uri"`
	Range *rawRange `json:"range"`
	// A LocationLink.
	TargetURI            string    `json:"targetUri"`
	TargetSelectionRange *rawRange `json:"targetSelectionRange"`
	TargetRange          *rawRange `json:"targetRange"`
}

// parseLocations reads Location, Location[], LocationLink[] or null.
func parseLocations(raw json.RawMessage) ([]rawLocation, error) {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []rawLocation
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
	} else {
		var one rawLocation
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, err
		}
		list = []rawLocation{one}
	}
	var out []rawLocation
	for _, l := range list {
		if l.TargetURI != "" {
			l.URI = l.TargetURI
			l.Range = l.TargetSelectionRange
			if l.Range == nil {
				l.Range = l.TargetRange
			}
		}
		if l.URI == "" || l.Range == nil {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

func (m *Manager) locations(ctx context.Context, p Position, method string, extra map[string]any) (LocationsResult, error) {
	res := LocationsResult{Locations: []Location{}}
	meta, err := m.ask(ctx, p.File, func(ctx context.Context, q *asked) error {
		pos, err := q.position(p)
		if err != nil {
			return err
		}
		params := map[string]any{
			"textDocument": map[string]any{"uri": fileURI(q.s.absPath(p.File))},
			"position":     pos,
		}
		for k, v := range extra {
			params[k] = v
		}
		if method == "textDocument/references" {
			file := path.Clean(p.File)
			done, l, err := q.wholeProject(ctx, file)
			defer done()
			if err != nil {
				return err
			}
			q.tsBuiltCaution(l, file)
			q.tsSayHidden(false)
		}
		var raw json.RawMessage
		if err := q.sess.conn.Call(ctx, method, params, &raw); err != nil {
			return err
		}
		locs, err := parseLocations(raw)
		if err != nil {
			return fmt.Errorf("lsp: reading the locations: %w", err)
		}
		f := &files{s: q.s}
		res.Locations = []Location{}
		for i, l := range locs {
			if len(res.Locations) >= q.s.m.opts.MaxLocations {
				q.meta.Truncated = true
				q.meta.More = len(locs) - i
				break
			}
			res.Locations = append(res.Locations, f.location(l.URI, *l.Range))
		}
		q.doubtful = len(res.Locations) == 0
		return nil
	})
	res.Meta = meta
	if !meta.Answered {
		res.Locations = []Location{} // an earlier try's answer is not one
	}
	return res, err
}

// Definition returns where the symbol at the position is defined.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) Definition(ctx context.Context, p Position) (LocationsResult, error) {
	return m.locations(ctx, p, "textDocument/definition", nil)
}

// References returns where the symbol at the position is used,
// including its declaration when asked.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) References(ctx context.Context, p Position, includeDeclaration bool) (LocationsResult, error) {
	return m.locations(ctx, p, "textDocument/references", map[string]any{
		"context": map[string]any{"includeDeclaration": includeDeclaration},
	})
}

// Hover returns what the server says about the symbol at the position.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) Hover(ctx context.Context, p Position) (HoverResult, error) {
	var res HoverResult
	meta, err := m.ask(ctx, p.File, func(ctx context.Context, q *asked) error {
		pos, err := q.position(p)
		if err != nil {
			return err
		}
		var raw struct {
			Contents json.RawMessage `json:"contents"`
		}
		if err := q.sess.conn.Call(ctx, "textDocument/hover", map[string]any{
			"textDocument": map[string]any{"uri": fileURI(q.s.absPath(p.File))},
			"position":     pos,
		}, &raw); err != nil {
			return err
		}
		text := hoverText(raw.Contents)
		var cut bool
		res.Text, cut = clipBytes(strings.TrimSpace(text), q.s.m.opts.MaxHoverBytes)
		if cut {
			q.meta.Truncated = true
		}
		q.doubtful = res.Text == ""
		return nil
	})
	res.Meta = meta
	if !meta.Answered {
		res.Text = ""
	}
	return res, err
}

// hoverText reads the contents of a hover: a MarkupContent, a
// MarkedString or an array of them.
func hoverText(raw json.RawMessage) string {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	switch raw[0] {
	case '"':
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	case '[':
		var items []json.RawMessage
		_ = json.Unmarshal(raw, &items)
		var parts []string
		for _, it := range items {
			if t := hoverText(it); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n\n")
	default:
		var v struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(raw, &v)
		return v.Value
	}
}

var symbolKinds = [...]string{
	1: "file", 2: "module", 3: "namespace", 4: "package", 5: "class",
	6: "method", 7: "property", 8: "field", 9: "constructor", 10: "enum",
	11: "interface", 12: "function", 13: "variable", 14: "constant",
	15: "string", 16: "number", 17: "boolean", 18: "array", 19: "object",
	20: "key", 21: "null", 22: "enum member", 23: "struct", 24: "event",
	25: "operator", 26: "type parameter",
}

func symbolKind(k int) string {
	if k >= 1 && k < len(symbolKinds) {
		return symbolKinds[k]
	}
	return fmt.Sprintf("kind %d", k)
}

type rawSymbol struct {
	Name           string          `json:"name"`
	Detail         string          `json:"detail"`
	Kind           int             `json:"kind"`
	ContainerName  string          `json:"containerName"`
	Range          *rawRange       `json:"range"`
	SelectionRange *rawRange       `json:"selectionRange"`
	Children       []rawSymbol     `json:"children"`
	Location       json.RawMessage `json:"location"`
}

// Symbols returns the symbols of a file, flattened, with the name of the
// symbol that holds each as its container.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) Symbols(ctx context.Context, file string) (SymbolsResult, error) {
	res := SymbolsResult{Symbols: []Symbol{}}
	meta, err := m.ask(ctx, file, func(ctx context.Context, q *asked) error {
		var raw []rawSymbol
		if err := q.sess.conn.Call(ctx, "textDocument/documentSymbol", map[string]any{
			"textDocument": map[string]any{"uri": fileURI(q.s.absPath(file))},
		}, &raw); err != nil {
			return err
		}
		f := &files{s: q.s}
		uri := fileURI(q.s.absPath(file))
		var walk func(list []rawSymbol, container string) bool
		walk = func(list []rawSymbol, container string) bool {
			for _, r := range list {
				if len(res.Symbols) >= q.s.m.opts.MaxLocations {
					q.meta.Truncated = true
					return false
				}
				s := f.symbol(uri, r)
				if container != "" {
					s.Container = container
				}
				res.Symbols = append(res.Symbols, s)
				if len(r.Children) > 0 {
					next := r.Name
					if container != "" {
						next = container + "." + r.Name
					}
					if !walk(r.Children, next) {
						return false
					}
				}
			}
			return true
		}
		res.Symbols = []Symbol{}
		walk(raw, "")
		if q.meta.Truncated {
			q.meta.More = countSymbols(raw) - len(res.Symbols)
		}
		q.doubtful = len(res.Symbols) == 0
		return nil
	})
	res.Meta = meta
	if !meta.Answered {
		res.Symbols = []Symbol{}
	}
	return res, err
}

// symbol converts a DocumentSymbol, a SymbolInformation or a
// WorkspaceSymbol. uri is the file a DocumentSymbol belongs to.
func (f *files) symbol(uri string, r rawSymbol) Symbol {
	s := Symbol{Name: r.Name, Kind: symbolKind(r.Kind), Detail: r.Detail, Container: r.ContainerName}
	rng := r.SelectionRange
	if rng == nil {
		rng = r.Range
	}
	if len(r.Location) > 0 && string(r.Location) != "null" {
		var l rawLocation
		if json.Unmarshal(r.Location, &l) == nil {
			uri, rng = l.URI, l.Range
		}
	}
	name, outside, lines := f.resolve(uri)
	s.File, s.Outside = name, outside
	if rng != nil {
		s.Line = rng.Start.Line + 1
		s.Column = column(lines, rng.Start.Line, rng.Start.Character)
	}
	return s
}

// WorkspaceSymbols searches the symbols of the workspace across every
// ready server. It starts none.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) WorkspaceSymbols(ctx context.Context, query string) (SymbolsResult, error) {
	res := SymbolsResult{Symbols: []Symbol{}}
	servers := m.list()
	found := make([][]Symbol, len(servers)) // each server's, by its place
	meta, err := m.acrossReady(ctx, servers, func(i int, s *server, noWait bool) (Meta, error) {
		part, err := m.askServer(ctx, s, "", noWait, func(ctx context.Context, q *asked) error {
			var raw []rawSymbol
			if q.sess.ts != nil {
				var err error
				if raw, err = q.tsSymbols(ctx, query); err != nil {
					return err
				}
			} else if err := q.sess.conn.Call(ctx, "workspace/symbol", map[string]any{"query": query}, &raw); err != nil {
				return err
			}
			f := &files{s: q.s}
			found[i] = nil
			for j, r := range raw {
				if len(found[i]) >= q.s.m.opts.MaxLocations {
					q.meta.Truncated = true
					q.meta.More = len(raw) - j
					break
				}
				found[i] = append(found[i], f.symbol("", r))
			}
			q.doubtful = len(found[i]) == 0
			return nil
		})
		if !part.Answered {
			found[i] = nil
		}
		return part, err
	})
	if err == nil {
		for _, symbols := range found {
			if over := len(res.Symbols) + len(symbols) - m.opts.MaxLocations; over > 0 {
				symbols = symbols[:len(symbols)-over]
				meta.Truncated = true
				meta.More += over
			}
			res.Symbols = append(res.Symbols, symbols...)
		}
	}
	meta.explain()
	res.Meta = meta
	return res, err
}

// acrossReady runs one query on every ready server and merges the Metas in
// the servers' order. ask is given the server's place in servers, and
// noWait for one that is not to be waited for; calls for different places
// may run at the same time.
//
// A server that is loading does not hold up what the others say. Those
// that are not loading are asked first; when one of them answered, a
// loading one is asked without waiting and so says that it is loading.
// With no answer to hand over, the loading ones are waited for side by
// side, so that each has the one query bound and not one after another.
func (m *Manager) acrossReady(ctx context.Context, servers []*server, ask func(i int, s *server, noWait bool) (Meta, error)) (Meta, error) {
	if m.isClosed() {
		return Meta{}, ErrClosed
	}
	var loaded, loading []int
	for i, s := range servers {
		switch {
		case s.status().State != StateReady:
		case s.isLoading():
			loading = append(loading, i)
		default:
			loaded = append(loaded, i)
		}
	}
	out := Meta{Pairs: m.Status()}
	if len(loaded)+len(loading) == 0 {
		out.Message = fmt.Sprintf("no language server is running; ask about a file to start the one that covers it, or start one with %s", m.opts.StartHint)
		return out, nil
	}
	parts := make([]Meta, len(servers))
	errs := make([]error, len(servers))
	answered := false
	for _, i := range loaded {
		if parts[i], errs[i] = ask(i, servers[i], false); errs[i] != nil {
			return Meta{}, errs[i]
		}
		answered = answered || parts[i].Answered
	}
	var wg sync.WaitGroup
	for _, i := range loading {
		if answered {
			parts[i], errs[i] = ask(i, servers[i], true)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			parts[i], errs[i] = ask(i, servers[i], false)
		}()
	}
	wg.Wait()
	var msgs []string
	for i, part := range parts { // the zero Meta of a server not asked adds nothing
		if errs[i] != nil {
			return Meta{}, errs[i]
		}
		out.Answered = out.Answered || part.Answered
		out.Behind = out.Behind || part.Behind
		out.Truncated = out.Truncated || part.Truncated
		out.More += part.More
		if part.Message != "" {
			msgs = append(msgs, part.Message)
		}
	}
	out.Message = strings.Join(msgs, "; ")
	return out, nil
}

type rawTextEdit struct {
	Range   rawRange `json:"range"`
	NewText string   `json:"newText"`
}

type rawWorkspaceEdit struct {
	Changes         map[string][]rawTextEdit `json:"changes"`
	DocumentChanges []json.RawMessage        `json:"documentChanges"`
}

// Rename asks the server for the edits that rename the symbol at the
// position. It applies nothing.
// A question the server did not answer comes back with Meta.Answered false
// and a nil error; see Meta.
func (m *Manager) Rename(ctx context.Context, p Position, newName string) (RenameResult, error) {
	res := RenameResult{Files: []FileEdits{}}
	meta, err := m.ask(ctx, p.File, func(ctx context.Context, q *asked) error {
		pos, err := q.position(p)
		if err != nil {
			return err
		}
		file := path.Clean(p.File)
		var name tsRenaming
		if q.sess.ts != nil {
			if name, err = q.tsRenames(ctx, file, pos, newName); err != nil {
				return err
			}
		}
		done, l, err := q.wholeProject(ctx, file)
		defer done()
		if err != nil {
			return err
		}
		q.tsBuiltCaution(l, file)
		var edit *rawWorkspaceEdit
		q.doubtful = true // until there are edits: a refusal is doubted too
		if err := q.sess.conn.Call(ctx, "textDocument/rename", map[string]any{
			"textDocument": map[string]any{"uri": fileURI(q.s.absPath(p.File))},
			"position":     pos,
			"newName":      newName,
		}, &edit); err != nil {
			// What rust-analyzer says of a module's name, which is its
			// file's: no client here is told how to move one.
			var je *jsonrpc.Error
			if errors.As(err, &je) && strings.Contains(je.Message, "does not support rename capability") {
				return &notAnswered{state: StateReady, msg: "this rename needs a file moved, which is not done here"}
			}
			return err
		}
		if edit == nil {
			return &notAnswered{state: StateReady, msg: "the server cannot rename the symbol at that position"}
		}
		res.Files, res.Unsupported = []FileEdits{}, nil
		opts := q.s.m.opts
		f := &files{s: q.s}
		named := func(uri string) string {
			n, _ := f.nameOf(uri)
			return n
		}
		addOp := func(text string) {
			if len(res.Unsupported) >= opts.MaxLocations {
				q.meta.Truncated = true
				q.meta.More++
				return
			}
			res.Unsupported = append(res.Unsupported, text)
		}
		byURI := map[string][]rawTextEdit{}
		for uri, edits := range edit.Changes {
			byURI[uri] = append(byURI[uri], edits...)
		}
		for _, raw := range edit.DocumentChanges {
			var probe struct {
				Kind         string `json:"kind"`
				URI          string `json:"uri"`
				OldURI       string `json:"oldUri"`
				NewURI       string `json:"newUri"`
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				Edits []rawTextEdit `json:"edits"`
			}
			if json.Unmarshal(raw, &probe) != nil {
				continue
			}
			switch probe.Kind {
			case "":
				byURI[probe.TextDocument.URI] = append(byURI[probe.TextDocument.URI], probe.Edits...)
			case "create":
				addOp("create file " + named(probe.URI))
			case "rename":
				addOp(fmt.Sprintf("rename file %s to %s", named(probe.OldURI), named(probe.NewURI)))
			case "delete":
				addOp("delete file " + named(probe.URI))
			default:
				clipped, _ := clipBytes(probe.Kind, 40)
				addOp(clipped + " " + named(probe.URI))
			}
		}
		type entry struct {
			uri, name string
			outside   bool
			raw       []rawTextEdit
		}
		entries := make([]entry, 0, len(byURI))
		named2 := map[string]int{} // two URIs may name one file
		for _, uri := range slices.Sorted(maps.Keys(byURI)) {
			name, outside := f.nameOf(uri)
			if i, ok := named2[name]; ok {
				entries[i].raw = append(entries[i].raw, byURI[uri]...)
				continue
			}
			named2[name] = len(entries)
			entries = append(entries, entry{uri, name, outside, byURI[uri]})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
		for i, e := range entries {
			raw, ok := distinctEdits(e.raw)
			if !ok {
				return &notAnswered{state: StateReady, msg: fmt.Sprintf("the server gave edits of %s that overlap, so none of them is given", e.name)}
			}
			entries[i].raw = raw
		}
		// The budget is spent before any file is read: only the files
		// that keep an edit are looked at.
		budget := opts.MaxLocations
		for i, e := range entries {
			if budget == 0 {
				q.meta.Truncated = true
				for _, rest := range entries[i:] {
					q.meta.More += len(rest.raw)
				}
				break
			}
			if len(e.raw) > budget {
				q.meta.More += len(e.raw) - budget
				e.raw = e.raw[:budget]
				q.meta.Truncated = true
			}
			budget -= len(e.raw)
			var lines []string
			if !e.outside {
				lines = f.get(e.name)
			}
			if q.sess.ts != nil {
				// Read now: the server may have answered from older text.
				if err := q.tsFits(e.name, e.outside, lines, e.raw, name); err != nil {
					return err
				}
			}
			fe := FileEdits{File: e.name, Outside: e.outside}
			for _, te := range e.raw {
				// A private name keeps its "#", given with it or not.
				if name.private() && !strings.HasPrefix(te.NewText, "#") {
					te.NewText = "#" + te.NewText
				}
				text, cut := clipBytes(te.NewText, opts.MaxEditBytes)
				if cut {
					q.meta.Truncated = true
				}
				fe.Edits = append(fe.Edits, Edit{
					Line:       te.Range.Start.Line + 1,
					Column:     column(lines, te.Range.Start.Line, te.Range.Start.Character),
					EndLine:    te.Range.End.Line + 1,
					EndColumn:  column(lines, te.Range.End.Line, te.Range.End.Character),
					NewText:    text,
					NewTextCut: cut,
					OldLine:    f.lineText(lines, te.Range.Start.Line),
				})
			}
			if len(fe.Edits) > 0 {
				res.Files = append(res.Files, fe)
			}
		}
		q.doubtful = len(res.Files) == 0 && len(res.Unsupported) == 0
		q.tsAliasCaution(res.Files)
		q.tsSayHidden(true)
		return nil
	})
	res.Meta = meta
	if !meta.Answered {
		res.Files, res.Unsupported = []FileEdits{}, nil
	}
	return res, err
}

// countSymbols counts a symbol tree's nodes.
func countSymbols(list []rawSymbol) int {
	n := len(list)
	for _, r := range list {
		n += countSymbols(r.Children)
	}
	return n
}
