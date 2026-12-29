package lsp

import (
	"cmp"
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// A server that pushes its diagnostics answers for the version of a document it
// was sent, and never says that it has looked at a file it was only told of, nor
// at what such a change broke elsewhere. gopls, asked for verbose progress,
// reports each diagnosis as work that begins when it takes the change and ends
// after it has published what it found, its delay included. That is what is
// waited for: no quiet after an answer says as much.

// diagnosingTitle begins the title of gopls's work of diagnosing, whatever
// caused it: an open, a change, a change on disk, the first load.
// loadFailureTitle is that of the work it keeps open, while a document is
// open, for as long as it cannot load the workspace.
const (
	diagnosingTitle  = "diagnosing "
	loadFailureTitle = "Error loading workspace"
)

// maxDiagnosing and maxTokenBytes bound what is kept of a server's diagnoses:
// gopls has a few at once, under short tokens.
const (
	maxDiagnosing = 1024
	maxTokenBytes = 128
)

// barrierMethod is a request no server knows. A server takes messages in order,
// so its answer comes after the beginning of every diagnosis of what was sent
// before it.
const barrierMethod = "$/agentecosystem/barrier"

// reportsDiagnosing says whether the pair's server is asked to say when it
// diagnoses.
func (p Pair) reportsDiagnosing() bool { return p.Ecosystem == "go" }

// goplsOptions is the pair's initialization options with what is asked of gopls
// where they say nothing of it: to report each diagnosis, and to begin it at
// once. Its delay is for a person who types; here a change is sent when a query
// asks, and the query waits it out. Options that are no object are kept.
func goplsOptions(options json.RawMessage) json.RawMessage {
	set := map[string]json.RawMessage{}
	if len(options) > 0 && json.Unmarshal(options, &set) != nil {
		return options
	}
	if set == nil { // "null"
		set = map[string]json.RawMessage{}
	}
	for key, value := range map[string]string{"verboseWorkDoneProgress": "true", "diagnosticsDelay": `"0s"`} {
		if _, ok := set[key]; !ok {
			set[key] = json.RawMessage(value)
		}
	}
	b, err := json.Marshal(set)
	if err != nil {
		return options
	}
	return b
}

// A diagnosing is what one run of a server that pushes has said of diagnosing
// what it was told. Each start has its own.
type diagnosing struct {
	mu      sync.Mutex
	running map[string]bool // the tokens of the diagnoses begun and not ended
	says    bool            // it has begun one, so it says when it has looked
	changed time.Time       // when it was last told of a change to a file
	ended   chan struct{}   // closed and replaced when one ends
	// failed is why the server says it cannot load the workspace, under the
	// token failedToken, and "" while it says no such thing.
	failed, failedToken string
}

func newDiagnosing() *diagnosing {
	return &diagnosing{running: map[string]bool{}, ended: make(chan struct{})}
}

// progress records a $/progress notification.
func (d *diagnosing) progress(params json.RawMessage) {
	var p struct {
		Token json.RawMessage `json:"token"`
		Value struct {
			Kind    string `json:"kind"`
			Title   string `json:"title"`
			Message string `json:"message"`
		} `json:"value"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.Token) > maxTokenBytes {
		return
	}
	token := string(p.Token)
	message, _ := clipBytes(p.Value.Message, maxDiagnosticMessageBytes)
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case p.Value.Kind == "begin" && strings.HasPrefix(p.Value.Title, diagnosingTitle) && len(d.running) < maxDiagnosing:
		d.running[token], d.says = true, true
	case p.Value.Kind == "end" && d.running[token]:
		delete(d.running, token)
		close(d.ended)
		d.ended = make(chan struct{})
	case p.Value.Kind == "begin" && p.Value.Title == loadFailureTitle:
		d.failed, d.failedToken = cmp.Or(message, loadFailureTitle), token
	case d.failed != "" && token == d.failedToken && p.Value.Kind == "report":
		d.failed = cmp.Or(message, d.failed)
	case token == d.failedToken && p.Value.Kind == "end":
		d.failed = ""
	}
}

// change records that the server was told of a change to a file.
func (d *diagnosing) change(at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.changed = at
}

// loadFailure is why the server says it cannot load the workspace, or "".
func (d *diagnosing) loadFailure() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failed
}

// diagnosed says whether the server has diagnosed what it was sent, as far as
// that can be known. One that has reported a diagnosing is waited for, within
// ctx, until what it began has ended. One that never has says no more for being
// waited for: for a list of every file (whole) it is not taken to have looked
// until the settle bound has passed since the last change it was told of. Of
// one file, its answer for the text sent is all there is.
func (s *server) diagnosed(ctx context.Context, sess session, whole bool) bool {
	if s.pair.reportsDiagnosing() {
		if err := sess.conn.Call(ctx, barrierMethod, nil, nil); err != nil && !refused(err) {
			return false
		}
	}
	d := sess.diag
	for {
		d.mu.Lock()
		says, running, changed, ended := d.says, len(d.running), d.changed, d.ended
		d.mu.Unlock()
		if !says {
			return !whole || changed.IsZero() || s.m.opts.now().Sub(changed) >= s.m.opts.SettleTimeout
		}
		if running == 0 {
			return true
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return false
		case <-sess.conn.Done():
			return false
		}
	}
}

// notLoaded says why the answers about a workspace gopls could not load prove
// little, or "". An error on the go.mod or go.work in the pair's directory says
// so; those of another module say nothing of this one. So does what gopls says
// while a document is open, which names no module for certain: it is not taken
// to be of this one while another's go.mod or go.work stands with an error.
func (s *server) notLoaded(sess session) string {
	root := s.m.ws.Root()
	own, another := "", false
	s.dmu.Lock()
	for uri, p := range s.diags {
		abs, _ := uriPath(uri)
		name, _ := placeFile(root, abs)
		base := path.Base(name)
		if base != "go.mod" && base != "go.work" || !slices.ContainsFunc(p.items, func(d rawDiagnostic) bool { return d.Severity == 1 }) {
			continue
		}
		if path.Dir(name) == path.Clean(s.pair.Dir) {
			own = max(own, name)
		} else {
			another = true
		}
	}
	s.dmu.Unlock()
	if why := sess.diag.loadFailure(); why != "" && !another {
		return "could not load the workspace: " + why
	}
	if own != "" {
		return "reports errors in " + own + ", so it may not have loaded the workspace"
	}
	return ""
}
