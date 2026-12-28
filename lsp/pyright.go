package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// What Pair.Pyright does: left alone, pyright answers with confidence from a
// view that is partial or old.

// pyScanned is what pyright logs once it has found the project's files.
var pyScanned = regexp.MustCompile(`^(Found \d+ source files?|No source files found\.)$`)

// scanned ends the loading of a pyright at that line.
func (l *loading) scanned(method string, params json.RawMessage) {
	var p struct {
		Message string `json:"message"`
	}
	if method != "window/logMessage" || json.Unmarshal(params, &p) != nil || !pyScanned.MatchString(p.Message) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unasked.Load() {
		return
	}
	l.quiescent, l.heard = true, true
	l.wake()
}

// rearm has the line waited for again. Only one that follows pyright's next
// question for its configuration counts: an earlier one may be of a listing
// made before the change.
func (l *loading) rearm() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.quiescent = false
	l.unasked.Store(true)
	l.reloads++
	l.wake()
}

// pyRequests is LSPClientRequests with the pair's .venv for the "python"
// section. It is named even when not there: pyright then runs nothing, and
// not the python of PATH.
func (s *server) pyRequests(l *loading) jsonrpc.RequestHandler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		res, err := jsonrpc.LSPClientRequests(ctx, method, params)
		values, ok := res.([]any) // one for each item of workspace/configuration
		if err != nil || !ok {
			return res, err
		}
		l.unasked.Store(false)
		var p struct {
			Items []struct {
				Section string `json:"section"`
			} `json:"items"`
		}
		_ = json.Unmarshal(params, &p)
		for i, item := range p.Items {
			if item.Section == "python" && i < len(values) {
				values[i] = map[string]any{"pythonPath": path.Join(s.root, ".venv/bin/python")}
			}
		}
		return values, nil
	}
}

// pyUnread is the state of a .venv that is there and cannot be read.
const pyUnread = "unread"

// pyEnv is the state of the pair's .venv: empty when there is none, else
// with the times of its site-packages directories, which an install and a
// removal move.
func (s *server) pyEnv() string {
	venv := path.Join(s.pair.Dir, ".venv")
	if _, err := fs.Stat(s.m.ws.FS(), venv); errors.Is(err, fs.ErrNotExist) {
		return ""
	} else if err != nil {
		return pyUnread
	}
	entries, _ := fs.ReadDir(s.m.ws.FS(), path.Join(venv, "lib"))
	var b strings.Builder
	b.WriteString("there")
	for _, e := range entries {
		if info, err := fs.Stat(s.m.ws.FS(), path.Join(venv, "lib", e.Name(), "site-packages")); err == nil {
			fmt.Fprintf(&b, " %s %d", e.Name(), info.ModTime().UnixNano())
		}
	}
	return b.String()
}

// pyAdded says whether git has added one of files since heads, each
// repository's. An edited file is seen at once, and a reload would drop what
// pyright has worked out.
func (s *server) pyAdded(ctx context.Context, heads map[string]string, files []string) bool {
	if len(files) == 0 {
		return false
	}
	for dir, head := range heads {
		if !slices.ContainsFunc(files, func(f string) bool { return walk.Within(f, dir) }) {
			continue
		}
		out, code, ok := s.gitIn(ctx, dir, "diff", "--name-only", "--no-renames", "--diff-filter=A", "--relative", "-z", head)
		if !ok || code != 0 || slices.ContainsFunc(splitNUL(out), func(p string) bool { return slices.Contains(files, path.Join(dir, p)) }) {
			return true
		}
	}
	return false
}

// pyReload has pyright read its configuration again, and with it list the
// project's files anew, when its environment changed or a file newly
// appeared: neither is seen at once otherwise. What is asked next waits for
// that. It is told again when it has not asked since it was last told, or
// every later query would wait in vain. The caller holds syncMu.
func (s *server) pyReload(ctx context.Context, sess session) {
	env := s.pyEnv()
	if env == s.env && !s.appeared && !sess.load.unasked.Load() {
		return
	}
	sess.load.rearm()
	if sess.conn.Notify(ctx, "workspace/didChangeConfiguration", map[string]any{"settings": nil}) == nil {
		s.env, s.appeared = env, false
	}
}

// pyCaution says what an answer may miss for want of the environment.
func (s *server) pyCaution() string {
	if !s.pair.Pyright {
		return ""
	}
	s.syncMu.Lock()
	env := s.env
	s.syncMu.Unlock()
	switch env {
	case "":
		return fmt.Sprintf("no .venv in %s: installed packages do not resolve; make one with uv sync", s.where())
	case pyUnread:
		return fmt.Sprintf(".venv in %s cannot be read in the workspace (a link may lead outside it), so a change of its packages is not noticed; start the server again after one", s.where())
	}
	return ""
}
