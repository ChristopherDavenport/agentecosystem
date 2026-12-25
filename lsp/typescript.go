package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// typescript-language-server is a front for TypeScript's own server,
// tsserver, and what it says over LSP alone is not enough to answer
// truthfully: it pushes diagnostics of three kinds separately, unversioned
// and not at all when a kind stays empty; it searches only the projects it
// happens to have loaded; and it does not read a changed file again for a
// moment. A pair with TSServer therefore asks tsserver itself, through the
// server's typescript.tsserverRequest command.

// tsRequestCommand passes a request on to tsserver.
const tsRequestCommand = "typescript.tsserverRequest"

// tsState is what one run of a typescript-language-server has said about
// itself, and what it has been told to load. Each start has its own.
type tsState struct {
	// on is set once initialize has offered tsRequestCommand.
	on atomic.Bool

	mu      sync.Mutex
	version string // of the TypeScript that answers
	source  string // where it is from: "workspace", "bundled" or "user-setting"
	warning string // what the server warned about the project's TypeScript

	// Guarded by the server's turn.
	listed   string                   // the listing at the last search; empty before one
	held     []string                 // the configs whose projects are held loaded
	info     map[string]tsProject     // what they list; cleared when a source changes
	configs  map[string]*tsConfigFile // what was read; cleared at a reload
	packages map[string]tsPackage     // the same
	stamps   map[string]tsStamp       // what a place without git last held
}

// hears records what the server says of its TypeScript, and reports
// whether the notification is dealt with and must go no further: tsserver
// is asked for diagnostics, so what it publishes is not kept.
func (t *tsState) hears(method string, params json.RawMessage) bool {
	switch method {
	case "textDocument/publishDiagnostics":
		return t.on.Load()
	case "$/typescriptVersion":
		var p struct {
			Version string `json:"version"`
			Source  string `json:"source"`
		}
		if json.Unmarshal(params, &p) == nil {
			t.mu.Lock()
			t.version, t.source = gist(p.Version), gist(p.Source)
			t.mu.Unlock()
		}
		return true
	case "window/showMessage":
		var p struct {
			Message string `json:"message"`
		}
		// The warning that the project's TypeScript, as TypeScript 7,
		// has no tsserver, and another answers in its place.
		if json.Unmarshal(params, &p) == nil && strings.Contains(p.Message, "TypeScript of the workspace") {
			t.mu.Lock()
			t.warning = gist(p.Message)
			t.mu.Unlock()
		}
	}
	return false
}

// offersCommand says whether the answer to initialize offers a command.
func offersCommand(result json.RawMessage, command string) bool {
	var r struct {
		Capabilities struct {
			ExecuteCommandProvider struct {
				Commands []string `json:"commands"`
			} `json:"executeCommandProvider"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(result, &r) != nil {
		return false
	}
	for _, c := range r.Capabilities.ExecuteCommandProvider.Commands {
		if c == command {
			return true
		}
	}
	return false
}

// takeTurn lets one query at a time at a tsserver: while the whole project
// is searched it holds a project of loose files that would otherwise change
// what other queries say. The returned function ends the turn.
func (s *server) takeTurn(ctx context.Context, sess session) (func(), error) {
	if sess.ts == nil {
		return func() {}, nil
	}
	select {
	case s.turn <- struct{}{}:
		return func() { <-s.turn }, nil
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}

// maxTSOpen is the most documents held open on a tsserver. It keeps the
// project of each in memory, so those no query has named of late are
// closed.
const maxTSOpen = 8

// tsKeepFew marks the document a query named and closes the ones named
// longest ago past the bound. The caller holds syncMu.
func (s *server) tsKeepFew(ctx context.Context, sess session, uri string) {
	s.uses++
	if d := s.docs[uri]; d != nil {
		d.used = s.uses
	}
	for len(s.docs) > maxTSOpen {
		oldest := ""
		for u, d := range s.docs {
			if oldest == "" || d.used < s.docs[oldest].used {
				oldest = u
			}
		}
		s.closeDoc(ctx, sess, oldest)
	}
}

// tsReserved are the words JavaScript keeps, which a name may not be.
var tsReserved = map[string]bool{
	"await": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "debugger": true, "default": true,
	"delete": true, "do": true, "else": true, "enum": true, "export": true,
	"extends": true, "false": true, "finally": true, "for": true,
	"function": true, "if": true, "implements": true, "import": true,
	"in": true, "instanceof": true, "interface": true, "let": true,
	"new": true, "null": true, "package": true, "private": true,
	"protected": true, "public": true, "return": true, "static": true,
	"super": true, "switch": true, "this": true, "throw": true, "true": true,
	"try": true, "typeof": true, "var": true, "void": true, "while": true,
	"with": true, "yield": true,
}

// tsIsName says whether a word is an identifier, a private one too.
func tsIsName(word string) bool {
	word = strings.TrimPrefix(word, "#")
	for i, r := range word {
		if !isNameRune(r) || i == 0 && unicode.IsDigit(r) {
			return false
		}
	}
	return word != "" && !tsReserved[word]
}

// tsRequest sends one request to tsserver and reads the body of its answer
// into out, which may be nil.
func tsRequest(ctx context.Context, conn *jsonrpc.Conn, command string, args, out any) error {
	list := []any{command}
	if args != nil {
		list = append(list, args)
	}
	var res struct {
		Type    string          `json:"type"`
		Success bool            `json:"success"`
		Body    json.RawMessage `json:"body"`
	}
	if err := conn.Call(ctx, "workspace/executeCommand", map[string]any{"command": tsRequestCommand, "arguments": list}, &res); err != nil {
		return err
	}
	if res.Type != "response" || !res.Success {
		return &notAnswered{state: StateReady, msg: fmt.Sprintf("TypeScript did not answer the %s request", command)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(res.Body, out); err != nil {
		return fmt.Errorf("lsp: reading TypeScript's answer to %s: %w", command, err)
	}
	return nil
}

// tsError cuts the stack trace from an error of tsserver's.
func tsError(msg string) string {
	msg, _, _ = strings.Cut(msg, "\n    at ")
	return gist(msg)
}

type tsProjectInfo struct {
	ConfigFileName          string   `json:"configFileName"`
	FileNames               []string `json:"fileNames"`
	LanguageServiceDisabled bool     `json:"languageServiceDisabled"`
}

// tsServes says why tsserver cannot answer about a file it holds: it turns
// its language service off for a project with too much JavaScript, and then
// answers everything empty. Asking also waits for the project to load.
func (s *server) tsServes(ctx context.Context, sess session, rel string) (tsProjectInfo, error) {
	var info tsProjectInfo
	err := tsRequest(ctx, sess.conn, "projectInfo", map[string]any{"file": s.absPath(rel), "needFileNameList": false}, &info)
	switch {
	case err != nil && !refused(err):
		return info, err
	case err == nil && info.LanguageServiceDisabled:
		return info, &notAnswered{state: StateReady, msg: fmt.Sprintf("%s has turned its language service off for the project of %s, which holds too much JavaScript, so it would answer nothing; exclude built and vendored files in its tsconfig.json", s.describe(), rel)}
	}
	return info, nil
}

type tsDiagnostic struct {
	Start struct {
		Line   int `json:"line"`
		Offset int `json:"offset"`
	} `json:"start"`
	End struct {
		Line   int `json:"line"`
		Offset int `json:"offset"`
	} `json:"end"`
	Text     string `json:"text"`
	Code     int    `json:"code"`
	Category string `json:"category"`
}

func (d tsDiagnostic) raw() rawDiagnostic {
	severity := map[string]int{"error": 1, "warning": 2, "message": 3, "suggestion": 4}[d.Category]
	return rawDiagnostic{
		Range: rawRange{
			Start: rawPosition{Line: d.Start.Line - 1, Character: d.Start.Offset - 1},
			End:   rawPosition{Line: d.End.Line - 1, Character: d.End.Offset - 1},
		},
		Severity: severity,
		Code:     json.RawMessage(strconv.Itoa(d.Code)),
		Source:   "typescript",
		Message:  d.Text,
	}
}

// tsReport gives the function that asks tsserver for a document's
// diagnostics: syntax, type and suggestion ones, of the text last sent.
// note is given what limits what an empty list proves.
func (s *server) tsReport(sess session, note func(string)) reportFunc {
	checked := map[string]bool{} // the config files looked at
	return func(ctx context.Context, uri string) ([]rawDiagnostic, bool, error) {
		abs, ok := uriPath(uri)
		if !ok {
			return nil, false, nil
		}
		rel, outside := placeFile(s.m.ws.Root(), abs)
		if outside {
			return nil, false, nil
		}
		// tsserver answers for the files it holds; one that changed since
		// the last commit need not be one. One opened to be asked about is
		// closed again, so that no more projects stay loaded than queries
		// have named.
		s.syncMu.Lock()
		_, wasOpen := s.docs[uri]
		err := s.openDoc(ctx, sess, rel)
		s.syncMu.Unlock()
		if err != nil {
			return nil, false, err
		}
		if !wasOpen {
			defer func() {
				s.syncMu.Lock()
				defer s.syncMu.Unlock()
				s.closeDoc(ctx, sess, uri)
			}()
		}
		info, err := s.tsServes(ctx, sess, rel)
		if err != nil {
			if na, ok := err.(*notAnswered); ok {
				note(na.msg)
			}
			return nil, false, err
		}
		if text := s.tsUnaliased(info, rel); text != "" {
			note(text)
		}
		args := map[string]any{"file": abs}
		var all []rawDiagnostic
		for _, command := range []string{"syntacticDiagnosticsSync", "semanticDiagnosticsSync", "suggestionDiagnosticsSync"} {
			var list []tsDiagnostic
			if err := tsRequest(ctx, sess.conn, command, args, &list); err != nil {
				return nil, false, err
			}
			for _, d := range list {
				all = append(all, d.raw())
			}
		}
		if config := info.ConfigFileName; path.Ext(config) == ".json" && !checked[config] {
			checked[config] = true
			if text := s.tsConfigErrors(ctx, sess, config); text != "" {
				note(text)
			}
		}
		return all, true, nil
	}
}

// tsConfigDiagnostics asks what is wrong with a project's config file.
func (s *server) tsConfigDiagnostics(ctx context.Context, sess session, config string) ([]tsDiagnostic, error) {
	var list []tsDiagnostic
	err := tsRequest(ctx, sess.conn, "semanticDiagnosticsSync", map[string]any{"file": config, "projectFileName": config}, &list)
	return list, err
}

// tsConfigErrors says what is wrong with a project's config file, which is
// not among the diagnostics of its sources. tsserver goes on with what it
// could read of it, so those may not be the compiler's.
func (s *server) tsConfigErrors(ctx context.Context, sess session, config string) string {
	list, err := s.tsConfigDiagnostics(ctx, sess, config)
	if err != nil || len(list) == 0 {
		return ""
	}
	name, _ := placeFile(s.m.ws.Root(), config)
	return fmt.Sprintf("%s has errors, so what is reported may not be what the compiler would report: line %d: %s", name, list[0].Start.Line, gist(list[0].Text))
}
