package reader

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxCargoBinaries = 10000 // artifacts remembered to name the binary of a header
	maxCargoErrored  = 1000  // headers cargo said failed, or packages that did not compile
	maxNestedRuns    = 16    // runs a test started, inside each other
)

var (
	sgrRE     = regexp.MustCompile("\x1b\\[[0-9;:]*m")
	runningRE = regexp.MustCompile(`^running (\d{1,9}) tests?$`)
	resultRE  = regexp.MustCompile(`^test result: (?:ok|FAILED)\. (\d{1,9}) passed; (\d{1,9}) failed; (\d{1,9}) ignored; (\d{1,9}) measured;`)
	sectionRE = regexp.MustCompile(`^---- (.+) std(?:out|err) ----$`)
	compileRE = regexp.MustCompile("^error: could not compile `([^`]+)`")
	rerunRE   = regexp.MustCompile("^error: (?:test|doctest) failed, to rerun pass `(?:-p ([^ `]+))?")
)

// cargoStatus are the words cargo starts its right-aligned progress lines
// with.
var cargoStatus = map[string]bool{
	"Adding": true, "Blocking": true, "Building": true, "Checking": true, "Compiling": true,
	"Dirty": true, "Doc-tests": true, "Documenting": true, "Downgrading": true, "Downloaded": true,
	"Downloading": true, "Finished": true, "Fresh": true, "Locking": true, "Packaging": true,
	"Removing": true, "Running": true, "Updating": true, "Upgrading": true, "Verifying": true,
}

// cargoMessage is the part read of a line cargo writes for
// --message-format json-render-diagnostics.
type cargoMessage struct {
	Reason    string `json:"reason"`
	PackageID string `json:"package_id"`
	Target    struct {
		Kind    []string `json:"kind"`
		Name    string   `json:"name"`
		Edition string   `json:"edition"`
	} `json:"target"`
	Executable *string `json:"executable"`
	Success    *bool   `json:"success"`
}

// A cargoHeader is the line cargo prints before it runs a test binary.
type cargoHeader struct {
	path   string // "tests/it.rs", "unittests src/lib.rs"
	binary string // the base name of the executable
	crate  string // the crate of a doc-tests header
	rerun  string // the package an error line names, when there was no header
	out    tail   // what was printed since the header
	failed bool   // a block under it had a failure
	error  bool   // cargo said the binary failed
}

// Where in a block's text the reader is. libtest prints a line for each
// test, then "failures:", what each failed test printed, "failures:" again,
// their names, and the result.
const (
	phaseResults = iota // the lines of the tests
	phaseReport         // after the first "failures:"
	phaseSection        // inside what a failed test printed
	phaseList           // after a "failures:" that may start the list of names
)

type cargoResult struct {
	name, outcome string
	other         string // for a failed test, another outcome it was reported with
	out           *tail  // what a failed test printed; nil when it cannot be kept
}

// A cargoBlock is what one test binary printed, from "running N tests".
type cargoBlock struct {
	header                  *cargoHeader
	tests                   int // N
	results                 []cargoResult
	index                   map[string]int // test name -> index in results
	passed, failed, skipped int
	kept                    int // failures with an out
	text                    tail

	// A test whose name was printed and whose result was not yet: with one
	// test thread, what the test writes to stdout itself lands between.
	// seen is the result the last line ended with, which is the test's
	// result only if no more of its output follows.
	open, seen string
	isOpen     bool

	phase, before int // before is the phase phaseList goes back to
	section       *tail
	list          []string

	errored bool // cargo's error line came: what follows is cargo's
	// moved is set when a header or cargo's error line came since the block
	// began: cargo has gone on, so another "running" line is another binary.
	moved bool
	// nested holds the number of tests of each run a test started, whose
	// lines are read past; lost is set when there were too many to follow.
	nested []int
	lost   bool
}

type cargoReader struct {
	o Options
	s Summary

	binaries  map[string]string // executable base name -> binary id
	libraries map[string]string // crate name -> package name
	built     bool              // build-finished came: no more cargo messages
	buildBad  bool

	pending *cargoHeader // the latest header no block has taken
	last    *cargoHeader // the latest header: cargo's error line is about it
	used    *cargoHeader // the latest header a block took
	errored []*cargoHeader
	block   *cargoBlock

	// What names are settled from at the end (cargonames.go).
	runs, docs []*cargoHeader // the "Running" and the doc-tests headers, in order
	blocks     []cargoRecord
	unpaired   bool // a bound was passed: the names stand as they are
	merges     bool // a library of an edition whose doc tests are merged

	held    []byte // the start of a line that cargo's cut (cargosplit.go)
	partial []byte // the start of a JSON message that cargo's cut
	tries   int    // lines tried as the rest of it
	joined  int    // bytes checked so far in joining messages
	// The line was cut at cargo's error line, after which a blank line came
	// that may be cargo's too.
	cutByError, blank bool
	finished          bool // cargo's "Finished" line has come
	compileFailed     map[string]bool
	diag              tail   // what was printed since cargo's last progress line
	diagBefore        string // and before that line
	all               tail
	errorLine, began  bool
}

// readCargoTest reads the merged output of `cargo test --workspace
// --no-fail-fast --message-format json-render-diagnostics`: cargo's
// messages and headers, and what libtest and rustdoc print for each test
// binary. Plain `cargo test` output reads too, with the paths cargo prints
// in place of package names.
//
// A Failure's Package is named as cargo-nextest names binaries: "pkg" for a
// library's unit tests, "pkg::name" for an integration test,
// "pkg::bin/name", "pkg::example/name" and "pkg::bench/name", and
// "pkg (doc-tests)". A binary that ends before it reports its result, as
// one does when a test calls std::process::exit, is a failure, whatever
// cargo's exit status says. So is a package that does not compile, and a
// binary with its own harness that cargo says failed. One with its own
// harness that prints "running N tests" and no result in libtest's words is
// taken to have ended early.
//
// A test can write to the output itself, past libtest's capture, as a
// process it starts does. A libtest run among a binary's lines, before
// cargo has gone on, is such a run and is not counted; so a test's own
// line that lands in the middle of one is lost with it, and a run holding
// that test to a list finds it missing. A child that runs cargo itself
// prints cargo's headers too, and its run is taken for the next binary's.
//
// A binary with its own harness prints no block, so where there is one the
// headers cannot be paired with the blocks at the end. A header that then
// overtakes the lines of the binary before it, as can happen where stdout
// and stderr are carried apart, misnames that binary's tests.
//
// Where stdout and stderr are carried apart, a whole line of cargo's can
// land in the middle of one of a binary's. A header or cargo's error line
// after other text is taken out and the line joined again, for the binaries
// and libraries cargo's messages named; in plain output it is not.
//
// The output is written by project code and can be forged like any test
// output; the reader is for the summary.
func readCargoTest(r io.Reader, o Options) (Summary, error) {
	c := &cargoReader{
		o:             o,
		binaries:      map[string]string{},
		libraries:     map[string]string{},
		compileFailed: map[string]bool{},
		diag:          tail{max: o.MaxFailureBytes},
		all:           tail{max: o.MaxFailureBytes},
	}
	in := newLimited(r, o.MaxInputBytes)
	ls := newLines(in, o.MaxLineBytes)
	var readErr error
	for {
		line, cut, err := ls.next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		c.line(string(line), cut)
	}
	if in.Cut {
		c.s.Truncated = true
	}
	c.release()
	c.end()
	return c.s, readErr
}

func (c *cargoReader) line(line string, cut bool) {
	if strings.Contains(line, "\x1b") {
		line = sgrRE.ReplaceAllString(line, "")
	}
	if cut {
		c.s.Unparsed++
	}
	// Cargo's error line can bring a blank line and "Caused by:" with it. A
	// blank line with something else after it ends the line that was cut,
	// which is settled before that something is read.
	switch {
	case c.blank:
		c.blank = false
		if line != "Caused by:" {
			c.release()
		}
	case c.cutByError && line == "" && len(c.held) > 0:
		c.blank = true
		return
	case len(c.held) > 0 && rerunRE.MatchString(line):
		c.cutByError = true // between the halves of a line
	}
	if !cut && (c.cutMessage(line) || c.takeApart(line)) {
		return
	}
	// A binary's first line is whole, and never the rest of another: joined,
	// its block would be lost and its result taken for the block before it.
	if !cut && runningRE.MatchString(line) {
		c.release()
	}
	// The rest of a line that was cut: cargo's own lines in between are
	// not it.
	if len(c.held) > 0 && (cut || !isStderrLine(line)) {
		line, c.held, c.cutByError = string(c.held)+line, c.held[:0], false
	}
	c.whole(line, cut)
}

// whole takes a line as it was written.
func (c *cargoReader) whole(line string, cut bool) {
	// Every message of cargo comes before it runs a test, so a test cannot
	// print one that counts.
	if !cut && !c.built && c.block == nil && strings.HasPrefix(line, "{") && c.message(line) {
		return
	}
	text := clean(line) + "\n"
	c.all.write(text)
	if !cut {
		if strings.HasPrefix(line, "    Finished ") {
			c.sawFinished(line)
		}
		if h := parseCargoHeader(line); h != nil {
			c.header(h)
			return
		}
	}
	if c.last != nil {
		c.last.out.write(text)
	}
	// Cargo's line can land anywhere among a binary's, so it is taken
	// wherever it is. Only inside what a test printed, with no other header
	// since that binary's, is it the test's own text: the binary has its
	// failure already.
	if !cut && (c.block == nil || c.block.phase != phaseSection || c.last != c.block.header) {
		if m := rerunRE.FindStringSubmatch(line); m != nil {
			c.rerun(m[1])
			return
		}
	}
	if c.block != nil {
		c.blockLine(line, text, cut)
		return
	}
	if cut {
		c.diag.write(text)
		return
	}
	if m := runningRE.FindStringSubmatch(line); m != nil {
		c.start(m[1])
		return
	}
	if m := compileRE.FindStringSubmatch(line); m != nil {
		c.compileError(clean(m[1]))
		return
	}
	if isCargoStatus(line) {
		c.progress()
		return
	}
	if strings.HasPrefix(line, "error") {
		c.errorLine = true
	}
	c.diag.write(text)
}

// message takes a line of cargo's JSON, and says whether it was one.
func (c *cargoReader) message(line string) bool {
	var m cargoMessage
	if json.Unmarshal([]byte(line), &m) != nil || m.Reason == "" {
		return false
	}
	switch m.Reason {
	case "build-finished":
		c.built = true
		c.buildBad = m.Success != nil && !*m.Success
	case "compiler-artifact":
		if len(m.Target.Kind) == 0 {
			break
		}
		pkg := clean(cargoPackage(m.PackageID))
		name := clean(m.Target.Name)
		var id string
		switch kind := m.Target.Kind[0]; kind {
		case "lib", "rlib", "dylib", "cdylib", "staticlib", "proc-macro":
			id = pkg
			c.merges = c.merges || m.Target.Edition >= "2024"
			c.remember(c.libraries, strings.ReplaceAll(name, "-", "_"), pkg)
		case "test":
			id = pkg + "::" + name
		case "bin", "example", "bench":
			id = pkg + "::" + kind + "/" + name
		}
		if id != "" && m.Executable != nil {
			c.remember(c.binaries, baseName(clean(*m.Executable)), id)
		}
	}
	return true
}

func (c *cargoReader) remember(m map[string]string, k, v string) {
	if _, ok := m[k]; !ok && len(m) >= maxCargoBinaries {
		c.s.Truncated = true
		return
	}
	m[k] = v
}

// cargoPackage is the package name in a package id, in the current form
// ("path+file:///w/a#my-a@0.1.0", or "...my-a#0.1.0" when the directory has
// the package's name) and the old one ("my-a 0.1.0 (path+file:///w/a)").
func cargoPackage(id string) string {
	if strings.HasSuffix(id, ")") && strings.Contains(id, " (") {
		name, _, _ := strings.Cut(id, " ")
		return name
	}
	url, fragment := id, ""
	if i := strings.LastIndex(id, "#"); i >= 0 {
		url, fragment = id[:i], id[i+1:]
	}
	if name, _, ok := strings.Cut(fragment, "@"); ok {
		return name
	}
	if fragment != "" && (fragment[0] < '0' || fragment[0] > '9') {
		return fragment
	}
	url, _, _ = strings.Cut(url, "?")
	return baseName(url)
}

func baseName(p string) string { return p[strings.LastIndexAny(p, `/\`)+1:] }

// isCargoStatus reports whether a line is one of cargo's progress lines,
// which it pads on the left.
func isCargoStatus(line string) bool {
	if !strings.HasPrefix(line, " ") {
		return false
	}
	word, _, _ := strings.Cut(strings.TrimLeft(line, " "), " ")
	return cargoStatus[word]
}

func parseCargoHeader(line string) *cargoHeader {
	if !strings.HasPrefix(line, " ") {
		return nil
	}
	t := strings.TrimLeft(line, " ")
	if crate, ok := strings.CutPrefix(t, "Doc-tests "); ok {
		if crate == "" || strings.Contains(crate, " ") {
			return nil
		}
		return &cargoHeader{crate: clean(crate)}
	}
	rest, ok := strings.CutPrefix(t, "Running ")
	if !ok || !strings.HasSuffix(rest, ")") {
		return nil
	}
	i := strings.LastIndex(rest, " (")
	if i < 0 {
		return nil
	}
	return &cargoHeader{path: clean(rest[:i]), binary: baseName(clean(rest[i+2 : len(rest)-1]))}
}

// header takes a header. Cargo writes it to stderr and libtest its lines to
// stdout, so where the two are carried apart a header can come a little
// early or late: a block that has none takes it, and otherwise the next
// block will.
func (c *cargoReader) header(h *cargoHeader) {
	h.out.max = c.o.MaxFailureBytes
	c.began = true
	// Only a header cargo said failed needs what was printed under it.
	if c.last != nil && !c.last.error {
		c.last.out = tail{}
	}
	c.last = h
	c.sawHeader(h)
	c.progress()
	if b := c.block; b != nil {
		if b.header == nil {
			b.header, c.used = h, h
			return
		}
		b.moved = true
		// The run being read past cannot have been a test's: cargo has
		// gone on, so the binary of the block is over.
		if len(b.nested) > 0 {
			c.finish(nil)
		}
	}
	c.pending = h
}

// progress starts a new run of diagnostics at a progress line of cargo's.
func (c *cargoReader) progress() {
	if s := c.diag.String(); strings.TrimSpace(s) != "" {
		c.diagBefore = s
	}
	c.diag = tail{max: c.o.MaxFailureBytes}
}

// rerun takes cargo's "error: test failed" line. Whether the binary had a
// failure of its own is only known at the end, since its lines may still be
// on their way.
func (c *cargoReader) rerun(pkg string) {
	c.errorLine = true
	if c.block != nil {
		c.block.errored, c.block.moved = true, true
	}
	h := c.last
	if h == nil {
		h = &cargoHeader{rerun: clean(pkg)}
	}
	if h.error {
		return
	}
	if len(c.errored) >= maxCargoErrored {
		c.s.Truncated = true
		return
	}
	h.error = true
	c.errored = append(c.errored, h)
}

func (c *cargoReader) compileError(pkg string) {
	c.errorLine = true
	out := c.diag.String()
	if strings.TrimSpace(out) == "" {
		out = c.diagBefore
	}
	c.progress()
	if c.compileFailed[pkg] {
		return // one failure for a package, not one for each of its targets
	}
	if len(c.compileFailed) >= maxCargoErrored {
		c.s.Truncated = true
		return
	}
	c.compileFailed[pkg] = true
	c.fail(Failure{Package: pkg, Output: out})
}

func (c *cargoReader) fail(f Failure) {
	c.s.Failed++
	c.keep(f)
}

func (c *cargoReader) keep(f Failure) {
	if len(c.s.Failures) < c.o.MaxFailures {
		c.s.Failures = append(c.s.Failures, f)
	} else {
		c.s.Truncated = true
	}
}

func (c *cargoReader) start(tests string) {
	n, _ := strconv.Atoi(tests)
	c.began = true
	b := &cargoBlock{header: c.pending, tests: n, index: map[string]int{}, text: tail{max: c.o.MaxFailureBytes}}
	if c.pending != nil {
		c.used, c.pending = c.pending, nil
	}
	c.block = b
}

// nestedLine reads past a run a test started, to its result line.
func (c *cargoReader) nestedLine(line, text string, cut bool) {
	b := c.block
	b.text.write(text)
	if cut {
		return
	}
	if m := runningRE.FindStringSubmatch(line); m != nil {
		c.nest(m[1])
		return
	}
	if n, ok := resultCounts(line); ok && n[0]+n[1]+n[2]+n[3] == b.nested[len(b.nested)-1] {
		b.nested = b.nested[:len(b.nested)-1]
	}
}

func (c *cargoReader) nest(tests string) {
	b := c.block
	if len(b.nested) >= maxNestedRuns {
		b.lost = true // no result line can be known to be the block's
		c.s.Truncated = true
		return
	}
	n, _ := strconv.Atoi(tests)
	b.nested = append(b.nested, n)
}

func (c *cargoReader) blockLine(line, text string, cut bool) {
	b := c.block
	if len(b.nested) > 0 {
		c.nestedLine(line, text, cut)
		return
	}
	if b.phase == phaseList {
		switch {
		case cut:
		case strings.TrimSpace(line) == "", isStderrLine(line):
			return
		case strings.HasPrefix(line, "    "):
			if len(b.list) < maxFailedSet {
				b.list = append(b.list, clean(line[4:]))
			}
			b.text.write(text)
			return
		case c.result(line):
			return
		}
		// Not the list: a test printed "failures:" itself.
		b.phase = b.before
		if b.phase == phaseSection && b.section != nil {
			b.section.write("failures:\n")
			for _, name := range b.list {
				b.section.write("    " + name + "\n")
			}
		}
		b.list = nil
	}
	b.text.write(text)
	if !cut && b.phase != phaseResults {
		if m := sectionRE.FindStringSubmatch(line); m != nil {
			if i, ok := b.index[clean(m[1])]; ok && b.results[i].outcome == OutcomeFail {
				b.phase, b.section = phaseSection, b.results[i].out
				return
			}
		}
	}
	if b.phase == phaseSection {
		// Nothing a test printed is a result. Only the list of names ends
		// what it printed, so a result line here is the test's own.
		if line == "failures:" && !cut {
			b.phase, b.before = phaseList, phaseSection
		} else if b.section != nil {
			b.section.write(text)
		}
		return
	}
	if cut {
		return
	}
	if m := runningRE.FindStringSubmatch(line); m != nil {
		if b.moved {
			c.finish(nil)
			c.start(m[1])
		} else {
			c.nest(m[1])
		}
		return
	}
	if c.result(line) {
		return
	}
	switch {
	case line == "failures:":
		c.commit()
		if b.phase == phaseResults {
			b.phase = phaseReport
		} else {
			b.phase, b.before = phaseList, phaseReport
		}
	case strings.TrimSpace(line) == "":
	case strings.HasPrefix(line, "test ") && strings.HasSuffix(line, " has been running for over 60 seconds"):
	case !b.isOpen && c.gluedLine(line):
	case strings.HasPrefix(line, "test ") && strings.Contains(line, " ... "):
		c.testLine(line)
	case isStderrLine(line):
	case b.isOpen:
		b.seen = endResult(line)
	case b.errored:
	default:
		c.s.Unparsed++
	}
}

// isStderrLine reports whether a line is one cargo writes to stderr, which
// can land among the lines of a test binary, and is not the rest of a line
// that was cut. A diagnostic's word counts with its colon and space, or its
// code: what is left of a test's name can be "error::case ... ok".
func isStderrLine(line string) bool {
	for _, start := range []string{"error: ", "error[", "warning: ", "warning[", cargoFutureNote,
		"  process didn't exit successfully", "    `"} { // and the targets cargo counts as failed
		if strings.HasPrefix(line, start) {
			return true
		}
	}
	return isCargoStatus(line) || line == "Caused by:"
}

// endResult is the result a line of a test's own output ends with, or "".
func endResult(line string) string {
	switch {
	case strings.HasSuffix(line, "ok"):
		return OutcomePass
	case strings.HasSuffix(line, "FAILED"):
		return OutcomeFail
	}
	return ""
}

func (c *cargoReader) testLine(line string) {
	b := c.block
	name, rest, _ := strings.Cut(strings.TrimPrefix(line, "test "), " ... ")
	name = clean(strings.TrimSuffix(name, " - should panic"))
	var outcome string
	switch {
	case rest == "ok":
		outcome = OutcomePass
	case rest == "FAILED":
		outcome = OutcomeFail
	case rest == "ignored", strings.HasPrefix(rest, "ignored, "):
		outcome = OutcomeSkip
	}
	// The next test's line ends the open one's output.
	if b.isOpen && b.seen != "" {
		c.commit()
	}
	switch {
	case outcome != "":
		c.record(name, outcome)
	case !b.isOpen:
		b.open, b.seen, b.isOpen = name, endResult(rest), true
	default:
		b.seen = endResult(rest) // the open test printed something like a test line
	}
}

// gluedLine takes a result that other output landed in front of, as when a
// test starts a process that writes to stdout with no newline:
// "hellotest name ... ok". Project code can print a whole line of a result
// as it is, so reading this one gives it nothing new. A name the block has
// already is not taken again, and an open test's line is left to it.
func (c *cargoReader) gluedLine(line string) bool {
	name, outcome := gluedResult(line)
	if outcome == "" {
		return false
	}
	name = clean(name)
	if _, ok := c.block.index[name]; ok {
		return false
	}
	c.record(name, outcome)
	return true
}

// gluedResult reads "test <name> ... <result>" at the end of a line that
// does not itself begin as a test's line. The outcome is "" when there is
// none. It costs no more than the line's length, whatever the line holds.
func gluedResult(line string) (name, outcome string) {
	if rest, ok := strings.CutPrefix(line, "test "); ok {
		if first, _, ok := strings.Cut(rest, " ... "); ok && isTestShape(strings.TrimSuffix(first, " - should panic")) {
			return "", "" // the line of that test
		}
	}
	for _, end := range []struct{ suffix, outcome string }{
		{" ... ok", OutcomePass}, {" ... FAILED", OutcomeFail}, {" ... ignored", OutcomeSkip}, {" ... ignored, ", OutcomeSkip},
	} {
		var head string
		if strings.HasSuffix(end.suffix, ", ") { // a reason follows
			i := strings.LastIndex(line, end.suffix)
			if i < 0 {
				continue
			}
			head = line[:i]
		} else {
			var ok bool
			if head, ok = strings.CutSuffix(line, end.suffix); !ok {
				continue
			}
		}
		head = strings.TrimSuffix(head, " - should panic")
		if name := lastTestName(head); name != "" {
			return name, end.outcome
		}
	}
	return "", ""
}

// lastTestName is the test name that ends a text after a "test ", or "".
func lastTestName(head string) string {
	// A doc test's name holds spaces: it starts with a path, then " - ".
	if isDocTestName(head) {
		for from := 0; ; {
			i := strings.Index(head[from:], " - ")
			if i < 0 {
				break
			}
			i += from
			start := strings.LastIndexByte(head[from:i], ' ') + 1 + from
			if strings.HasSuffix(head[:start], "test ") {
				return head[start:]
			}
			from = i + len(" -")
		}
	}
	i := strings.LastIndex(head, "test ")
	if i < 0 {
		return ""
	}
	if name := head[i+len("test "):]; name != "" && !strings.Contains(name, " ") {
		return name
	}
	return ""
}

// isTestShape reports whether a name is one libtest or rustdoc gives: a
// path with no space, or a doc test's.
func isTestShape(name string) bool {
	path, _, spaced := strings.Cut(name, " ")
	if !spaced {
		return name != ""
	}
	return strings.HasPrefix(name[len(path):], " - ") && isDocTestName(name)
}

// commit records the open test's result, if the last line of its output
// ended with one.
func (c *cargoReader) commit() {
	b := c.block
	if b.isOpen && b.seen != "" {
		c.record(b.open, b.seen)
		b.open, b.seen, b.isOpen = "", "", false
	}
}

// record adds a test's result to the block. A test reported FAILED stays
// failed, whatever is printed after.
func (c *cargoReader) record(name, outcome string) {
	b := c.block
	i, seen := b.index[name]
	if seen {
		if outcome != OutcomeFail || b.results[i].outcome == OutcomeFail {
			if outcome != OutcomeFail && b.results[i].outcome == OutcomeFail {
				b.results[i].other = outcome
			}
			c.s.Unparsed++
			return
		}
		b.results[i].other = b.results[i].outcome
		switch b.results[i].outcome {
		case OutcomePass:
			b.passed--
		case OutcomeSkip:
			b.skipped--
		}
	}
	switch outcome {
	case OutcomePass:
		b.passed++
	case OutcomeSkip:
		b.skipped++
	case OutcomeFail:
		b.failed++
	}
	if !seen {
		if len(b.results) >= maxFailedSet {
			c.s.Truncated = true
			return
		}
		i = len(b.results)
		b.results = append(b.results, cargoResult{name: name})
		b.index[name] = i
	}
	b.results[i].outcome = outcome
	if outcome == OutcomeFail && len(c.s.Failures)+b.kept < c.o.MaxFailures {
		b.results[i].out = &tail{max: c.o.MaxFailureBytes}
		b.kept++
	}
}

// result takes a block's result line, and says whether it was one. Its
// counts must add up to the number of tests the block said it runs: a line
// whose counts do not is one a test printed.
func (c *cargoReader) result(line string) bool {
	n, ok := resultCounts(line)
	if !ok || c.block.lost || n[0]+n[1]+n[2]+n[3] != c.block.tests {
		return false
	}
	c.finish(&n)
	return true
}

// resultCounts are the passed, failed, ignored and measured of a result
// line.
func resultCounts(line string) (n [4]int, ok bool) {
	m := resultRE.FindStringSubmatch(line)
	if m == nil {
		return n, false
	}
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return n, true
}

// unfail takes back the block's failures when libtest's result says that
// nothing failed and it listed no names: each FAILED line was one a test
// printed. A test keeps the other outcome it was reported with, and is
// dropped when there is none. This gives nothing away: whoever can print
// the result line that brings it about can print any line, and a test that
// is expected and dropped is missing to whoever holds the run to it.
func (c *cargoReader) unfail() {
	b := c.block
	kept := b.results[:0]
	for _, r := range b.results {
		if r.outcome == OutcomeFail {
			b.failed--
			c.s.Unparsed++
			switch r.other {
			case OutcomePass:
				b.passed++
			case OutcomeSkip:
				b.skipped++
			default:
				continue
			}
			r.outcome, r.out = r.other, nil
		}
		kept = append(kept, r)
	}
	b.results = kept
}

// finish ends the block: with its result line's counts, or, with none, as a
// binary that ended early.
func (c *cargoReader) finish(counts *[4]int) {
	b := c.block
	if counts != nil {
		c.commit()
		// The list of names is libtest's own account of what failed.
		for _, name := range b.list {
			if i, ok := b.index[name]; !ok || b.results[i].outcome != OutcomeFail {
				c.record(name, OutcomeFail)
			}
		}
		if counts[1] == 0 && len(b.list) == 0 {
			c.unfail()
		}
		// Lines a test's output garbled are counted from the result line.
		// It never lowers what was read.
		for i, have := range []*int{&b.passed, &b.failed, &b.skipped} {
			if d := counts[i] - *have; d > 0 {
				*have += d
				c.s.Unparsed += d
			}
		}
	}
	h := b.header
	if h == nil {
		h = c.used
	}
	pkg := c.name(h)
	early := counts == nil
	record := cargoRecord{header: h, failed: b.failed > 0 || early, kind: blockKind(b),
		failures: len(c.s.Failures), ran: len(c.s.Ran)}
	c.s.Passed += b.passed
	c.s.Skipped += b.skipped
	c.s.Failed += b.failed
	for _, r := range b.results {
		if r.outcome == OutcomeFail {
			f := Failure{Package: pkg, Test: r.name}
			if r.out != nil {
				f.Output = r.out.String()
			}
			c.keep(f)
		}
		c.ran(Result{Package: pkg, Test: r.name, Outcome: r.outcome})
	}
	if early {
		var test string
		if b.isOpen {
			test = b.open
			c.ran(Result{Package: pkg, Test: test, Outcome: OutcomeFail})
		}
		b.text.write("\n[the test binary ended before it reported its result]")
		c.fail(Failure{Package: pkg, Test: test, Output: b.text.String()})
	}
	record.failuresEnd, record.ranEnd = len(c.s.Failures), len(c.s.Ran)
	c.sawBlock(record)
	c.block = nil
}

func (c *cargoReader) ran(r Result) {
	if len(c.s.Ran) < c.o.MaxRan {
		c.s.Ran = append(c.s.Ran, r)
	} else {
		c.s.Truncated = true
	}
}

// name is the Package of what ran under a header.
func (c *cargoReader) name(h *cargoHeader) string {
	switch {
	case h == nil:
		return ""
	case h.crate != "":
		pkg, ok := c.libraries[h.crate]
		if !ok {
			pkg = h.crate
		}
		return pkg + " (doc-tests)"
	}
	if id, ok := c.binaries[h.binary]; ok {
		return id
	}
	if h.path != "" {
		return h.path
	}
	return h.rerun
}

// end settles what only the end of the output settles.
func (c *cargoReader) end() {
	if c.block != nil {
		c.finish(nil)
	}
	c.settle()
	// A binary with its own harness prints no result: cargo's word that it
	// failed is all there is.
	for _, h := range c.errored {
		if !h.failed {
			c.fail(Failure{Package: c.name(h), Output: h.out.String()})
		}
	}
	// Cargo itself failed: a manifest it cannot read, a dependency it
	// cannot find offline, a build script.
	if c.s.Failed == 0 && (c.buildBad || c.errorLine && !c.began) {
		c.fail(Failure{Output: c.all.String()})
	}
}
