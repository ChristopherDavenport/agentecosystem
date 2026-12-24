package reader

import (
	"regexp"
	"strings"
)

// Between the last of its JSON messages and its first header cargo writes a
// few lines more, and where stderr lags, one of them, or one from just
// before, can cut what the first binary prints. A cut "running N tests"
// line hides a binary that ends early, so these are taken out too.

var (
	// cargoFinishedRE is cargo's "Finished" line, which it writes once. The
	// form without backticks is older cargo's.
	cargoFinishedRE = regexp.MustCompile("    Finished (?:`[^`]*` profile|(?:dev|test|release|bench)) \\[[^\\]]*\\] target\\(s\\) in (?:\\d+m \\d{2}s|\\d+\\.\\d{2}s)$")

	// cargoLateRE are the others, whole: the report of what a later Rust
	// will refuse and its note, which follow "Finished", and a count of
	// warnings, a package being compiled and a wait for a lock, which go
	// before it. A compiler diagnostic can be any words, and is not taken.
	cargoLateRE = regexp.MustCompile("(?:" + strings.Join([]string{
		"warning: the following packages contain code that will be rejected by a future version of Rust: .+",
		cargoFutureNote + ", use the option `--future-incompat-report`, or run `cargo report future-incompatibilities --id \\d+`",
		"warning: `[^`]+` \\([^`]*\\) generated \\d+ warnings?(?: \\(.*\\))?",
		"    Blocking waiting for file lock on [A-Za-z ]+",
		"   (?:Compiling|Checking) [A-Za-z0-9_-]+ v\\d+\\.\\d+\\.\\d+[A-Za-z0-9.+-]*(?: \\(.*\\))?",
	}, "|") + ")$")
)

const cargoFutureNote = "note: to see what the problems were"

// takeLate takes one of those lines out from after other text, and says
// whether there was one. Cargo writes them to stderr before its first
// header, so once a header has come the words are a test's, and so they are
// before the build is done, when no test has run, or with no message to say
// what was built.
func (c *cargoReader) takeLate(line string) bool {
	if !c.built || c.last != nil || len(c.binaries)+len(c.libraries) == 0 {
		return false
	}
	at := cargoLateRE.FindStringIndex(line)
	if at == nil && !c.finished {
		if at = cargoFinishedRE.FindStringIndex(line); at != nil && at[0] > 0 {
			c.finished = true
		}
	}
	if at == nil || at[0] == 0 {
		return false
	}
	c.hold(line[:at[0]])
	c.all.write(clean(line[at[0]:]) + "\n")
	return true
}

// sawFinished notes cargo's "Finished" line where it came as it was written.
func (c *cargoReader) sawFinished(line string) {
	if at := cargoFinishedRE.FindStringIndex(line); at != nil && at[0] == 0 {
		c.finished = true
	}
}
