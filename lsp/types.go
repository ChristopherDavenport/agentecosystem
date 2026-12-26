// Package lsp runs language servers in a place and asks them questions.
//
// A [Manager] holds one state machine for each [Pair] of ecosystem and
// directory: off, starting, ready or failed. Only a query or an explicit
// [Manager.Start] starts a server, and only when the [Options.Allow]
// policy says so; a server that dies stays failed until it is started
// again. The queries (definition, references, hover, symbols, rename and
// diagnostics) are reads. Before a query is answered the manager tells
// the server of the files that changed in the place, so the answer is
// about the tree as it is. Nothing is pushed: what a server knows reaches
// the caller only when it asks.
//
// [Discover] finds a place's pairs from its marker files, within bounds.
// [Locate] finds the pair of one file, in the file's repository, when it
// is asked about, and [Manager.Add] adds it to a running manager.
//
// The server runs through the place's [agentworkspace.Starter] and is
// spoken to over its standard input and output; files are read through
// the place's file system and commands run through its Exec, so the
// place may be a container or a remote one. The package offers a Go API
// with plain result structs that marshal to JSON; tools over it are
// written elsewhere.
package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
)

// State is where a server is in its life.
type State string

// The states of a server, as machine 3 of the design has them.
const (
	// StateOff means no process runs and nothing is starting one.
	StateOff State = "off"
	// StateStarting means the process was started and has not answered
	// initialize yet.
	StateStarting State = "starting"
	// StateReady means the server answered initialize and its process is
	// alive.
	StateReady State = "ready"
	// StateFailed means the start did not finish, or the process ended.
	// Only Start moves it on.
	StateFailed State = "failed"
)

// A Pair names one language server: the command that runs it, the
// directory of the place it serves and the files that belong to it.
type Pair struct {
	// Ecosystem names the ecosystem, such as "go".
	Ecosystem string `json:"ecosystem"`
	// Dir is the directory the server serves, relative to the
	// workspace root. Empty means the root.
	Dir string `json:"dir"`
	// Command is the command line that starts the server.
	Command []string `json:"command"`
	// Globs say which files belong to the pair, relative to Dir, such
	// as "**/*.go". A "**" segment matches any number of directories
	// and a "{a,b}" group alternates.
	Globs []string `json:"globs"`
	// LanguageID is the languageId sent in didOpen, such as "go".
	LanguageID string `json:"languageId"`
	// LanguageIDs, by a file's extension with its dot, such as ".tsx",
	// replaces LanguageID for the files that have it.
	LanguageIDs map[string]string `json:"languageIds,omitempty"`
	// AwaitQuiescent says that the server answers initialize before it
	// has loaded the project, and says through experimental/serverStatus
	// when it has. A query waits for that, within its own bound, and is
	// unanswered when the bound passes first. A server that never says so
	// is never taken to be loaded. The health it reports with that is said
	// in an answer's Message: an error on every answer, a warning on
	// diagnostics and on answers that hold nothing. When the server offers
	// pull diagnostics, Diagnostics asks for them: such a server publishes
	// only what changed, so no publish need follow an edit.
	AwaitQuiescent bool `json:"awaitQuiescent,omitempty"`
	// TSServer says that the server is typescript-language-server, and
	// takes effect when it offers its typescript.tsserverRequest command.
	// Through it Diagnostics asks TypeScript for the diagnostics of each
	// file, since the published ones are not final; before references, a
	// rename or a search of the workspace's symbols the TypeScript projects
	// under Dir are loaded, up to a bound, those nearest the asked file
	// first; before every query the files are compared with what they were
	// and tsserver is told of what differs; an answer says in Message when
	// it may be short; and Rename gives no edit that does not replace, in
	// the file as it is now, what tsserver says it renames. Few documents
	// are held open, and one query at a time is asked of such a server.
	TSServer bool `json:"tsserver,omitempty"`
	// Pyright says that the server is pyright-langserver. It is given .venv
	// under Dir as its environment, there or not: with none it runs no python,
	// installed packages do not resolve and an answer says so. A query waits,
	// as with AwaitQuiescent, for its log line that the files are listed, and
	// again after it is told to read its configuration, which it is when that
	// environment's packages change or a file newly appears. Diagnostics are
	// pulled.
	Pyright bool `json:"pyright,omitempty"`
	// InitializationOptions, when not empty, is sent as initialize's
	// initializationOptions. It must be JSON.
	InitializationOptions json.RawMessage `json:"initializationOptions,omitempty"`
}

// clone returns a pair that shares no slice with p.
func (p Pair) clone() Pair {
	p.Command = slices.Clone(p.Command)
	p.Globs = slices.Clone(p.Globs)
	p.LanguageIDs = maps.Clone(p.LanguageIDs)
	p.InitializationOptions = slices.Clone(p.InitializationOptions)
	return p
}

// languageID is the languageId a file is opened as.
func (p Pair) languageID(file string) string {
	if id := p.LanguageIDs[path.Ext(file)]; id != "" {
		return id
	}
	return p.LanguageID
}

// A PairStatus is one pair's state, as Status lists it.
type PairStatus struct {
	Ecosystem string   `json:"ecosystem"`
	Dir       string   `json:"dir"`
	Command   []string `json:"command"`
	Globs     []string `json:"globs,omitempty"`
	State     State    `json:"state"`
	// Starts counts how many times the server was started.
	Starts int `json:"starts"`
	// StoppedFor, when the manager stopped this pair to make room under
	// MaxRunning, names the pair it made room for. It stays until the
	// pair is started again.
	StoppedFor string `json:"stoppedFor,omitempty"`
	// Added says that the pair was given to Add, not to NewManager.
	Added bool `json:"added,omitempty"`
	// Failure, for a failed pair, says why and what the server printed,
	// clipped.
	Failure string `json:"failure,omitempty"`
}

// Options bounds and configures a Manager. The zero value is usable: a
// zero bound takes its default. A nil Allow refuses every start.
type Options struct {
	// Allow decides whether a pair's server may be started. A nil
	// error allows it; a non-nil error's text says what would allow it,
	// and is told to the caller.
	Allow func(ctx context.Context, p Pair) error
	// StartTimeout bounds a start, up to the answer to initialize.
	// Default 60 seconds.
	StartTimeout time.Duration
	// QueryTimeout bounds one query, its sync included. Default 30
	// seconds.
	QueryTimeout time.Duration
	// SettleTimeout bounds how long Diagnostics waits for the server to
	// answer for the versions just sent. Default 5 seconds.
	SettleTimeout time.Duration
	// SyncTimeout bounds the listing of changed files. Default 5
	// seconds.
	SyncTimeout time.Duration
	// MaxSyncFiles is the most changed files one listing may name; past
	// it the sync is skipped and answers say the server may be behind.
	// Default 5000.
	MaxSyncFiles int
	// MaxFileBytes is the largest file sent to a server. Default 4 MiB.
	MaxFileBytes int64
	// CloseTimeout bounds the shutdown of each server at Close.
	// Default 5 seconds.
	CloseTimeout time.Duration
	// StartHint is how a message tells the reader to start a server, such
	// as a tool name the layer above serves. Default "Start".
	StartHint string
	// StopHint is how a message tells the reader to stop a server.
	// Default "language_server stop".
	StopHint string
	// MaxRunning is the most servers that run at once, counting those
	// starting and ready. Zero takes the default, 4; a negative number
	// sets no cap. A start that would pass it first stops the ready
	// server whose last query is oldest, and says so; with none idle to
	// stop, the start is refused. A stopped server's process may still be
	// exiting for a moment while the new one starts, so the number of
	// processes can pass the cap briefly.
	MaxRunning int
	// MaxLocations is the most locations, symbols or edits one answer
	// holds. Default 200.
	MaxLocations int
	// MaxLineBytes clips the text of a location's line. Default 200.
	MaxLineBytes int
	// MaxHoverBytes clips hover text. Default 4096.
	MaxHoverBytes int
	// MaxDiagnosticsPerFile bounds the diagnostics listed for one file.
	// Default 50.
	MaxDiagnosticsPerFile int
	// MaxDiagnostics bounds the diagnostics listed in all. Default 500.
	MaxDiagnostics int
	// MaxUnsettled bounds the files listed as unsettled. Default 50.
	MaxUnsettled int
	// MaxFilesKept is the most files whose diagnostics the client keeps
	// for one server. A publish for a new file past it is dropped and
	// counted. It is also the most files one call of Diagnostics with no
	// file asks a server that is pulled from. Default 2000.
	MaxFilesKept int
	// MaxItemsKept is the most diagnostics kept for one file, errors
	// first. The rest are dropped and counted. Default 200.
	MaxItemsKept int
	// MaxFailureBytes clips what a failed server printed. Default 2048.
	MaxFailureBytes int
	// MaxEditBytes clips the new text of one rename edit. Default 4096.
	MaxEditBytes int

	// after is the clock the bounds wait on, replaced in tests. It
	// returns a channel that receives after the duration. The default is
	// time.After.
	after func(d time.Duration) <-chan time.Time
	// now is the clock that orders the servers by their last query.
	now func() time.Time
}

func (o Options) withDefaults() Options {
	dur := func(p *time.Duration, d time.Duration) {
		if *p <= 0 {
			*p = d
		}
	}
	num := func(p *int, n int) {
		if *p <= 0 {
			*p = n
		}
	}
	dur(&o.StartTimeout, 60*time.Second)
	dur(&o.QueryTimeout, 30*time.Second)
	dur(&o.SettleTimeout, 5*time.Second)
	dur(&o.SyncTimeout, 5*time.Second)
	dur(&o.CloseTimeout, 5*time.Second)
	if o.StartHint == "" {
		o.StartHint = "Start"
	}
	if o.StopHint == "" {
		o.StopHint = "language_server stop"
	}
	if o.MaxRunning == 0 {
		o.MaxRunning = 4
	}
	num(&o.MaxSyncFiles, 5000)
	num(&o.MaxLocations, 200)
	num(&o.MaxLineBytes, 200)
	num(&o.MaxHoverBytes, 4096)
	num(&o.MaxDiagnosticsPerFile, 50)
	num(&o.MaxDiagnostics, 500)
	num(&o.MaxUnsettled, 50)
	num(&o.MaxFailureBytes, 2048)
	num(&o.MaxFilesKept, 2000)
	num(&o.MaxItemsKept, 200)
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = 4 << 20
	}
	num(&o.MaxEditBytes, 4096)
	if o.now == nil {
		o.now = time.Now
	}
	if o.after == nil {
		o.after = time.After
	}
	return o
}

// AllowAll is an Options.Allow that allows every start.
func AllowAll(context.Context, Pair) error { return nil }

// ErrClosed is returned by a Manager's methods after Close.
var ErrClosed = errors.New("lsp: the manager is closed")

// Meta is what every query answer carries. A question the server did
// not answer, for any reason of the server's or the place's, is a Meta
// with Answered false and a Message, returned with a nil error; an
// error from a query method means the caller's context ended or the
// manager is closed.
type Meta struct {
	// Answered is true when a ready server answered the question.
	Answered bool `json:"answered"`
	// Message, when the question was not answered, says why and what
	// would change it. On an answered result it is a caution, such as
	// that the server may be behind.
	Message string `json:"message,omitempty"`
	// State is the state of the server that was asked, empty when no
	// pair covers the question.
	State State `json:"state,omitempty"`
	// Server is the pair that was asked.
	Server *PairStatus `json:"server,omitempty"`
	// Pairs lists every pair, when none covers the file.
	Pairs []PairStatus `json:"pairs,omitempty"`
	// Behind is true when the server may not have seen the latest
	// changes: the listing of changed files was skipped or cut.
	Behind bool `json:"behind,omitempty"`
	// Stopped names the pairs the manager stopped to make room for this
	// question's server, under Options.MaxRunning; Message says so.
	Stopped []string `json:"stopped,omitempty"`
	// Truncated is true when a bound cut the data.
	Truncated bool `json:"truncated,omitempty"`
	// More counts the items a bound cut (locations, symbols, edits,
	// diagnostics), when the count is known; zero does not mean none
	// were cut, Truncated says that.
	More int `json:"more,omitempty"`
}

// explain gives a reason to an answer marked as short or behind that has
// none yet: neither mark is left without a word.
func (m *Meta) explain() {
	if m.Message != "" {
		return
	}
	var why []string
	if m.Behind {
		why = append(why, "the language server may not have seen the latest changes")
	}
	if m.Truncated {
		why = append(why, "the answer was cut to a bound and does not hold everything")
	}
	m.Message = strings.Join(why, "; ")
}
