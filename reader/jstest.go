package reader

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// JSTestNodeReporter is the value for node's --test-reporter that the
// js-test reader reads: a module that prints one line for each test that
// passed or failed, for each summary and for each piece a test printed or
// node says of a file, and one line when the run's events end. Every line
// is the word "agentecosystem-node-test", a space and a JSON object. What a
// test printed is inside a JSON string, so it cannot be taken for a line of
// its own. The argument holds no character that a data URL reads as
// anything else. It works from node 18.
const JSTestNodeReporter = "data:text/javascript," +
	`import{resolve}from'node:path';` +
	`export default async function*(s){let n=0,m=0;` +
	`for await(const{type:t,data:d}of s){let o;` +
	`if(t==='test:stdout'||t==='test:stderr')o={type:t,file:d.file,message:String(d.message).slice(-8192)};` +
	// Why a file failed after its tests is said only here; node 18 and 20
	// do not say of which file.
	`else if(t==='test:diagnostic')o={type:t,file:d.file,message:String(d.message).slice(0,4096)+'\n'};` +
	`else if(t==='test:pass'||t==='test:fail'||t==='test:summary'){` +
	`const x=d.details,e=x&&x.error,c=e&&e.cause;` +
	`if(t!=='test:summary'){if(x&&x.type==='suite')m++;else n++}` +
	`o={type:t,file:d.file,name:d.name,nesting:d.nesting,` +
	`self:d.nesting===0&&!!d.file&&resolve(String(d.name))===d.file,` +
	`skip:d.skip!==undefined&&d.skip!==false,todo:d.todo!==undefined&&d.todo!==false,` +
	`kind:x&&x.type,failure:e&&e.failureType,error:e&&String(c&&c.stack||c||e.message).slice(0,4096),` +
	`counts:d.counts,success:d.success}}` +
	`else continue;` +
	`yield 'agentecosystem-node-test '+JSON.stringify(o)+'\n'}` +
	// The end says how many results were printed, so that a lost one shows.
	`yield 'agentecosystem-node-test {"type":"end","counts":{"tests":'+n+',"suites":'+m+'}}\n'}`

const (
	// jsNodeMark starts a line of the reporter. It has a quote with no
	// backslash, so it cannot stand inside a string of a JSON report.
	jsNodeMark   = `agentecosystem-node-test {"`
	jsNodePrefix = "agentecosystem-node-test "

	// A report starts with `{"num`, one of jsReportWords and
	// `TestSuites"`: vitest's {"numTotalTestSuites" and jest's
	// {"numFailedTestSuites". Inside a string the quote has a backslash, so
	// this stands only where a report begins.
	jsReportStart = `{"num`
	// jsKeyBytes is how far a quote is looked for where a start breaks off.
	jsKeyBytes = 64
	jsMarkMax  = len(jsReportStart) + len("RuntimeErrorTestSuites\"") + jsKeyBytes + 1

	maxJSSilent  = 5      // files that reported no test, named in a failure
	maxJSTests   = 100000 // tests remembered, to keep one of each name
	maxJSFiles   = 10000  // files of node whose printed text is kept
	maxJSNesting = 64     // node's nesting, and the depth of skipped JSON
)

// The outcomes of a test, the worse the greater. Of two results of one
// name in one file the worse is kept. A test that did not run is neither
// counted nor listed in Ran: what holds it fails.
const (
	jsPass = iota + 1
	jsSkip
	jsNotRun
	jsFail
)

// readJSTest reads the merged output of one run of vitest or jest with a
// JSON report, or of node --test with JSTestNodeReporter.
//
// vitest and jest: the report is one JSON object starting with
// {"num…TestSuites" that has testResults and success. It may follow other
// text on its line and be followed by more. It is read as a stream, so
// MaxLineBytes does not cut it. The last report counts. A report that
// starts after it and cannot be read is a failure, so that text written
// into the true report cannot leave an earlier, printed one to stand. Only
// what starts as a report of these runners does so: other objects whose
// first key begins with "num" are text like any other.
//
// node: the reporter's lines. A run whose last line is not the reporter's
// end was cut and fails, as does one with fewer results than the end, or
// node's summary (node 22 on), counts. Its exit status and summary do not
// tell of a suite that failed in a hook or its own body (node 22 and 25
// succeed), so the suite's event is a failure.
//
// Ran holds every test, not suites, named by the titles from the outermost
// down, joined by " > ", with Package the file. A test with subtests that
// failed only through them is in Ran as failed and in neither Failed nor
// Failures. A file that failed outside a test, and a suite that failed of
// itself (a hook, or its own body), is a Failure with an empty Test or the
// suite's name. Output of a failure is the first part of the error, not
// the last, since the message stands first.
//
// A file of node that reports only a passing test of its own name ran no
// test: a test called process.exit(0), or the file has no test. It is
// counted in Unparsed and nowhere else, and is no failure by itself; a
// caller with a list of expected tests sees them missing. A suite that
// node skips reports none of its tests; one Skipped stands for it. A run
// of node that reports no test at all, as when it finds no test file, is a
// failure that names the first of those files. For vitest and jest their
// own report stands, as with --passWithNoTests.
//
// vitest reports a test that did not finish as "pending", even in a file
// it calls passed (vitest 2 and 4, when a worker is killed), so that is a
// failure of the file. In a file of vitest that failed outside its tests,
// "skipped" tests are not told from ones a failed hook left out, and are
// taken as not run. jest says "pending" for a skipped test.
//
// What is left: a report or lines that project code prints are believed
// where the runner prints none after them, as when a test kills the runner
// after printing a report of its own, or a process it started prints one
// after the true one. The exit status is the caller's to judge: vitest
// reports success with status 1 for an error outside any test. A node run
// without isolation between files lets a test print the reporter's lines.
// The output is of one command: of two runs of node in one output, a second
// cut before its first line does not show.
func readJSTest(r io.Reader, o Options) (Summary, error) {
	in := newLimited(r, o.MaxInputBytes)
	node := newJSNode(o)
	sc := newJSScan(in, o)
	sc.lines.node = node

	var report *jsResults
	var after int64 // where the latest report ended, or one started
	broken := false // the latest report that started could not be read
	unread := 0
	for found := sc.seek(); found != jsNone; found = sc.seek() {
		start := sc.off
		if found == jsStart {
			res, n, err := jsReport(&jsSegment{sc: sc, start: start}, o)
			if err == nil {
				report, after, broken = res, start+n, false
				continue
			}
		}
		broken, after = true, start
		unread++
		// Get past the start of the report that failed.
		if sc.off == start {
			sc.consume(1)
		}
	}
	sc.lines.end()

	var res *jsResults
	why := func(text string) string { return jsNote(sc.printed.String(), text, o.MaxFailureBytes) }
	switch {
	// node's lines are the run's where no report comes after them, so
	// that lines a test printed cannot stand for a report that was cut.
	case node.lines > 0 && node.at >= after:
		res = node.finish(why)
	case report != nil:
		res = report
		if broken {
			res.fail(testKey{}, why("a later report could not be read"))
		}
		if !res.success && res.failed() == 0 {
			res.fail(testKey{}, why("the report says the run did not succeed and names no failure"))
		}
		res.unparsed += unread
	default:
		res = newJSResults(o)
		res.unparsed = unread
		text := "no report of the tests in the output"
		if broken {
			text = "the report of the tests could not be read"
		}
		res.fail(testKey{}, why(text))
	}
	if in.Cut {
		res.truncated = true
		res.fail(testKey{}, why("the output is longer than what is read"))
	}
	err := sc.err
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return res.summary(), err
}

// jsNote is what was printed, and then why it is a failure.
func jsNote(printed, note string, max int) string {
	t := tail{max: max}
	t.write(printed)
	if printed != "" && !strings.HasSuffix(printed, "\n") {
		t.write("\n")
	}
	t.write("[" + note + "]")
	return t.String()
}

// jsHead is the first max bytes of s.
func jsHead(s string, max int) string {
	s = clean(s)
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// jsRel is the path of a report relative to root where it is under it, and
// as the report has it where it is not. A backslash separates only where
// root is a path of Windows: elsewhere it is part of a name.
func jsRel(root, p string) string {
	if strings.HasPrefix(p, "file://") {
		// node 18 names a test's file by its URL.
		if u, err := url.Parse(p); err == nil {
			p = u.Path
		}
	}
	p = clean(p)
	if root == "" {
		return p
	}
	windows := strings.HasPrefix(root, `\\`) || len(root) > 1 && root[1] == ':'
	// Cleaned first, so that ".." cannot lead out from under root.
	cleaned := func(s string) string {
		if windows {
			s = strings.ReplaceAll(s, `\`, "/")
		}
		return path.Clean(s)
	}
	under := strings.TrimSuffix(cleaned(root), "/") + "/"
	if rest, ok := strings.CutPrefix(cleaned(p), under); ok && rest != "" {
		return rest
	}
	return p
}

// jsScan hands out the input once: to the reader of node's lines and the
// tail of what was printed as it is used, and to the reader of reports.
type jsScan struct {
	r       io.Reader
	mem     []byte // what buf is a part of
	buf     []byte // read and not used
	off     int64  // of buf[0] in the input
	err     error  // what ended r
	lines   jsLines
	printed tail
}

func newJSScan(r io.Reader, o Options) *jsScan {
	mem := make([]byte, 128<<10)
	return &jsScan{r: r, mem: mem, buf: mem[:0], printed: tail{max: o.MaxFailureBytes}}
}

func (s *jsScan) consume(n int) {
	b := s.buf[:n]
	s.lines.write(b, s.off)
	if len(b) > s.printed.max {
		s.printed.cut = true
		b = b[len(b)-s.printed.max:]
	}
	s.printed.write(string(b))
	s.off += int64(n)
	s.buf = s.buf[n:]
}

// fill reads more into buf, and reports whether it got any.
func (s *jsScan) fill() bool {
	if cap(s.buf)-len(s.buf) < len(s.mem)/4 {
		s.buf = s.mem[:copy(s.mem, s.buf)]
	}
	for range 100 {
		if s.err != nil || len(s.buf) == cap(s.buf) {
			return false
		}
		n, err := s.r.Read(s.buf[len(s.buf):cap(s.buf)])
		s.buf = s.buf[:len(s.buf)+n]
		s.err = err
		if n > 0 {
			return true
		}
	}
	s.err = io.ErrNoProgress
	return false
}

// What jsMark finds: the start of a report, or of one that is damaged.
const (
	jsNone = iota
	jsStart
	jsDamaged
)

var jsReportWords = []string{"Total", "Failed", "Passed", "Pending", "RuntimeError"}

var jsReportStarts = func() [][]byte {
	var all [][]byte
	for _, w := range jsReportWords {
		all = append(all, []byte(jsReportStart+w+`TestSuites"`))
	}
	return all
}()

// jsMark looks for the start of a report in b. found says that one starts
// at i, whole or damaged; with jsNone no report starts before i, and more
// input is needed to say more. At the end of the input a start that is cut
// counts as damaged, down to its first byte, so that a run cut there does
// not leave an earlier report to stand.
func jsMark(b []byte, eof bool) (i, found int) {
	for from := 0; ; {
		j := bytes.Index(b[from:], []byte(jsReportStart))
		if j < 0 {
			if eof {
				for n := len(jsReportStart) - 1; n > 0; n-- {
					if bytes.HasSuffix(b[from:], []byte(jsReportStart[:n])) {
						return len(b) - n, jsDamaged
					}
				}
				return len(b), jsNone
			}
			return max(from, len(b)-len(jsReportStart)+1), jsNone
		}
		at := from + j
		switch found, more := jsStartsAt(b[at:], eof); {
		case more:
			return at, jsNone
		case found != jsNone:
			return at, found
		}
		from = at + 1
	}
}

// jsStartsAt says what b, which begins with jsReportStart, is the start of,
// or that more input is needed to say.
//
// A start that breaks off is damaged, as when something was written into
// it, unless it reads as another object's key, which a quote ends soon:
// {"number of rows": or {"numTotalRows". One that breaks off right after
// `{"num` is damaged only where a line ends there, so that other keys which
// begin so are left alone.
func jsStartsAt(b []byte, eof bool) (found int, more bool) {
	n := 0 // how much of a start b has
	for _, start := range jsReportStarts {
		k := 0
		for k < len(start) && k < len(b) && b[k] == start[k] {
			k++
		}
		if k == len(start) {
			return jsStart, false
		}
		n = max(n, k)
	}
	if n == len(b) {
		if eof {
			return jsDamaged, false
		}
		return jsNone, true
	}
	if n == len(jsReportStart) && b[n] >= ' ' {
		return jsNone, false
	}
	rest := b[n:min(len(b), n+jsKeyBytes)]
	for _, c := range rest {
		switch {
		case c == '"':
			return jsNone, false
		case c < ' ':
			return jsDamaged, false
		}
	}
	if len(rest) < jsKeyBytes && !eof {
		return jsNone, true
	}
	return jsDamaged, false
}

// seek uses the input up to the next report, and says what is there.
func (s *jsScan) seek() int {
	for {
		i, found := jsMark(s.buf, s.err != nil)
		s.consume(i)
		if found != jsNone {
			return found
		}
		if !s.fill() && len(s.buf) == 0 {
			return jsNone
		}
	}
}

// jsSegment reads one report's text: from where it starts to where the
// next one starts, so that a report which was cut short does not take the
// next one with it, and so that none is kept to be read again.
type jsSegment struct {
	sc    *jsScan
	start int64
}

func (g *jsSegment) Read(p []byte) (int, error) {
	s := g.sc
	for {
		skip := 0
		if s.off == g.start && len(s.buf) > 0 {
			skip = 1 // this report's own start
		}
		window := s.buf[skip:min(len(s.buf), skip+len(p)+jsMarkMax)]
		whole := len(window) == len(s.buf)-skip
		i, found := jsMark(window, whole && s.err != nil)
		if n := min(skip+i, len(p)); n > 0 {
			copy(p, s.buf[:n])
			s.consume(n)
			return n, nil
		}
		if found != jsNone || s.err != nil {
			return 0, io.EOF
		}
		s.fill() // and look again, as it may have ended the input
	}
}

type jsAssertion struct {
	AncestorTitles  []string `json:"ancestorTitles"`
	Title           string   `json:"title"`
	Status          string   `json:"status"`
	FailureMessages []string `json:"failureMessages"`
}

type jsTest struct {
	name, status, out string
}

// jsReport reads one report, and says how many bytes it took.
func jsReport(r io.Reader, o Options) (*jsResults, int64, error) {
	d := json.NewDecoder(r)
	res := newJSResults(o)
	jest, interrupted, results := false, false, false
	var success *bool
	err := jsObject(d, func(key string) error {
		switch key {
		case "success":
			return d.Decode(&success)
		case "wasInterrupted":
			return d.Decode(&interrupted)
		case "numRuntimeErrorTestSuites":
			// jest's alone, and before testResults in its order.
			jest = true
			return jsSkipValue(d)
		case "testResults":
			results = true
			return jsArray(d, func() error { return jsFile(d, res, jest) })
		}
		return jsSkipValue(d)
	})
	if err != nil {
		return nil, 0, err
	}
	if success == nil || !results {
		return nil, 0, errors.New("reader: not a report")
	}
	res.success = *success
	if interrupted {
		res.fail(testKey{}, "[the run was interrupted]")
	}
	return res, d.InputOffset(), nil
}

// jsFile reads one of testResults. Its name and status may come after its
// tests, so the tests are held until it ends.
func jsFile(d *json.Decoder, res *jsResults, jest bool) error {
	var name, status, message string
	var tests []jsTest
	listed := false // the entry has assertionResults
	count, failed, kept := 0, 0, 0
	extra := map[string]int{} // statuses of the tests past the bound
	err := jsObject(d, func(key string) error {
		switch key {
		case "name":
			return d.Decode(&name)
		case "status":
			return d.Decode(&status)
		case "message":
			return d.Decode(&message)
		case "assertionResults":
			listed = true
			return jsArray(d, func() error {
				var a jsAssertion
				if err := d.Decode(&a); err != nil {
					return err
				}
				count++
				t := jsTest{status: a.Status}
				if a.Status == "failed" {
					failed++
					if kept < res.o.MaxFailures {
						kept++
						t.out = jsHead(strings.Join(a.FailureMessages, "\n"), res.o.MaxFailureBytes)
					}
				}
				if len(tests) >= maxJSTests {
					extra[a.Status]++
					return nil
				}
				t.name = clean(strings.Join(append(a.AncestorTitles, a.Title), " > "))
				tests = append(tests, t)
				return nil
			})
		}
		return jsSkipValue(d)
	})
	if err != nil {
		return err
	}
	if !listed {
		return errors.New("reader: a file of the report has no tests listed")
	}
	pkg := jsRel(res.o.Root, name)
	// The file failed and no test of it says so.
	outside := status == "failed" && failed == 0
	outcome := func(s string) int {
		switch s {
		case "passed":
			return jsPass
		case "failed":
			return jsFail
		case "todo":
			return jsSkip
		case "skipped":
			if jest || !outside {
				return jsSkip
			}
		case "pending", "disabled":
			if jest {
				return jsSkip
			}
		}
		return jsNotRun
	}
	notRun := 0
	for _, t := range tests {
		oc := outcome(t.status)
		if oc == jsNotRun {
			notRun++
		}
		res.add(testKey{pkg, t.name}, jsRec{outcome: oc, own: oc == jsFail, ran: true, out: t.out})
	}
	for s, n := range extra {
		res.truncated = true
		switch outcome(s) {
		case jsPass:
			res.more.Passed += n
		case jsSkip:
			res.more.Skipped += n
		case jsFail:
			res.more.Failed += n
		default:
			notRun += n
		}
	}
	known := slices.Contains([]string{"passed", "failed", "focused", "skipped", "pending", "todo", "disabled"}, status)
	if outside || !known || (count == 0 && message != "") || (notRun > 0 && failed == 0) {
		out := jsHead(message, res.o.MaxFailureBytes)
		if out == "" {
			out = "[the file failed outside a test; the report gives no reason]"
			if notRun > 0 {
				out = "[" + strconv.Itoa(notRun) + " tests of the file did not run]"
			}
		}
		res.fail(testKey{pkg: pkg}, out)
	}
	return nil
}

// jsObject reads an object, giving each key to value, which reads it.
func jsObject(d *json.Decoder, value func(key string) error) error {
	if err := jsDelim(d, '{'); err != nil {
		return err
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return err
		}
		key, ok := t.(string)
		if !ok {
			return errors.New("reader: not a report")
		}
		if err := value(key); err != nil {
			return err
		}
	}
	return jsDelim(d, '}')
}

func jsArray(d *json.Decoder, value func() error) error {
	if err := jsDelim(d, '['); err != nil {
		return err
	}
	for d.More() {
		if err := value(); err != nil {
			return err
		}
	}
	return jsDelim(d, ']')
}

func jsDelim(d *json.Decoder, want json.Delim) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	if t != want {
		return errors.New("reader: not a report")
	}
	return nil
}

// jsSkipValue reads past a value without keeping it.
func jsSkipValue(d *json.Decoder) error {
	depth := 0
	for {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > maxJSNesting {
				return errors.New("reader: the report is nested deeper than the bound")
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

type jsKey struct {
	testKey
	suite bool
}

type jsRec struct {
	outcome int
	own     bool // counts in Failed and is listed in Failures
	ran     bool // a test, listed in Ran
	out     string
}

// jsResults are the tests and failures of one report, or of node's lines.
type jsResults struct {
	o         Options
	index     map[jsKey]int
	keys      []jsKey
	recs      []jsRec
	more      Summary // counted past the bound
	success   bool
	truncated bool
	unparsed  int
}

func newJSResults(o Options) *jsResults {
	return &jsResults{o: o}
}

func (r *jsResults) add(k testKey, rec jsRec) {
	key := jsKey{k, !rec.ran && k.test != ""}
	if i, ok := r.index[key]; ok {
		old := &r.recs[i]
		own := old.own || rec.own
		if rec.outcome > old.outcome {
			*old = rec
		}
		old.own = own && old.outcome == jsFail
		return
	}
	// The failures of files are kept past the bound: there are few names.
	if len(r.recs) >= maxJSTests && !(rec.outcome == jsFail && k.test == "") {
		r.truncated = true
		switch {
		case rec.outcome == jsFail && rec.own:
			r.more.Failed++
		case rec.outcome == jsPass:
			r.more.Passed++
		case rec.outcome == jsSkip:
			r.more.Skipped++
		}
		return
	}
	if r.index == nil {
		r.index = map[jsKey]int{}
	}
	r.index[key] = len(r.recs)
	r.keys = append(r.keys, key)
	r.recs = append(r.recs, rec)
}

// fail adds a failure that is of no test.
func (r *jsResults) fail(k testKey, out string) {
	r.add(k, jsRec{outcome: jsFail, own: true, out: out})
}

func (r *jsResults) failed() int {
	n := r.more.Failed
	for _, rec := range r.recs {
		if rec.own {
			n++
		}
	}
	return n
}

func (r *jsResults) summary() Summary {
	s := r.more
	s.Truncated, s.Unparsed = r.truncated, r.unparsed
	for i, rec := range r.recs {
		k := r.keys[i]
		outcome := ""
		switch rec.outcome {
		case jsPass:
			s.Passed++
			outcome = OutcomePass
		case jsSkip:
			s.Skipped++
			outcome = OutcomeSkip
		case jsFail:
			outcome = OutcomeFail
			if !rec.own {
				break
			}
			s.Failed++
			if len(s.Failures) < r.o.MaxFailures {
				s.Failures = append(s.Failures, Failure{Package: k.pkg, Test: k.test, Output: jsHead(rec.out, r.o.MaxFailureBytes)})
			} else {
				s.Truncated = true
			}
		}
		if rec.ran && outcome != "" {
			if len(s.Ran) < r.o.MaxRan {
				s.Ran = append(s.Ran, Result{Package: k.pkg, Test: k.test, Outcome: outcome})
			} else {
				s.Truncated = true
			}
		}
	}
	return s
}

// jsLines finds the reporter's lines in the input.
type jsLines struct {
	node  *jsNode
	line  []byte
	at    int64 // of line[0] in the input
	found bool  // line starts with the mark
	cut   bool
}

func (l *jsLines) write(b []byte, off int64) {
	for len(b) > 0 {
		part, rest, whole := bytes.Cut(b, []byte("\n"))
		l.part(part, off)
		if whole {
			l.end()
		}
		off += int64(len(b) - len(rest))
		b = rest
	}
}

// part adds to the line. A line without the mark is kept only as far as a
// mark could still begin in it.
func (l *jsLines) part(b []byte, off int64) {
	for len(b) > 0 {
		n := min(len(b), 4096)
		if len(l.line) == 0 {
			l.at = off
		}
		if l.found {
			room := l.node.o.MaxLineBytes - len(l.line)
			if n > room {
				l.cut = true
			}
			l.line = append(l.line, b[:max(0, min(n, room))]...)
		} else {
			l.line = append(l.line, b[:n]...)
			if i := bytes.Index(l.line, []byte(jsNodeMark)); i >= 0 {
				l.found = true
				l.at += int64(i)
				l.line = l.line[:copy(l.line, l.line[i:])]
				if len(l.line) > l.node.o.MaxLineBytes {
					l.line, l.cut = l.line[:l.node.o.MaxLineBytes], true
				}
			} else if drop := len(l.line) - len(jsNodeMark) + 1; drop > 0 {
				l.line = l.line[:copy(l.line, l.line[drop:])]
				l.at += int64(drop)
			}
		}
		off += int64(n)
		b = b[n:]
	}
}

func (l *jsLines) end() {
	if l.found {
		l.node.read(l.line, l.at, l.cut)
	}
	l.line, l.found, l.cut = l.line[:0], false, false
}

// jsPrinted says whether a line is of text, not of a result.
func jsPrinted(body []byte) bool {
	return bytes.HasPrefix(body, []byte(`{"type":"test:std`)) || bytes.HasPrefix(body, []byte(`{"type":"test:diagnostic"`))
}

type jsCounts struct {
	Tests  int `json:"tests"`
	Suites int `json:"suites"`
}

type jsEvent struct {
	Type    string    `json:"type"`
	File    string    `json:"file"`
	Name    string    `json:"name"`
	Nesting int       `json:"nesting"`
	Self    bool      `json:"self"`
	Skip    bool      `json:"skip"`
	Todo    bool      `json:"todo"`
	Kind    string    `json:"kind"`
	Failure string    `json:"failure"`
	Error   string    `json:"error"`
	Message string    `json:"message"`
	Counts  *jsCounts `json:"counts"`
	Success *bool     `json:"success"`
}

// A jsTree is a test of node with the tests in it.
type jsTree struct {
	name        string
	suite       bool
	failed      bool
	skipped     bool
	throughSubs bool // failed because a test in it did
	out         string
	children    []*jsTree
}

// jsNode collects node's events. They come with the tests in a test before
// it, so each waits by its file and nesting for what holds it.
type jsNode struct {
	o       Options
	res     *jsResults
	lines   int
	at      int64 // where the last line started
	ended   bool
	open    map[string][][]*jsTree
	files   []string // of open, in the order they came
	waiting int
	printed map[string]*tail
	// bad are the files whose summary says they did not succeed.
	bad  []string
	lost int
	// silent are the first files that passed and reported no test.
	silent []string
	// seen counts the results read, ran those the reporter says it
	// printed, and summed those node's summary counts.
	seen, ran, summed jsCounts
	finalSaidFail     bool
}

func newJSNode(o Options) *jsNode {
	return &jsNode{o: o, res: newJSResults(o), open: map[string][][]*jsTree{}, printed: map[string]*tail{}}
}

func (n *jsNode) read(line []byte, at int64, cut bool) {
	n.lines++
	n.at = at
	n.ended = false
	body := line[min(len(jsNodePrefix), len(line)):]
	var ev jsEvent
	if cut || json.Unmarshal(bytes.TrimSpace(body), &ev) != nil {
		n.res.unparsed++
		// A cut line of what a test printed loses no result.
		if !cut || !jsPrinted(body) {
			n.lost++
		}
		return
	}
	switch ev.Type {
	case "end":
		n.ended = true
		if ev.Counts != nil {
			n.ran.Tests += ev.Counts.Tests
			n.ran.Suites += ev.Counts.Suites
		}
	case "test:stdout", "test:stderr", "test:diagnostic":
		file := jsRel(n.o.Root, ev.File)
		t := n.printed[file]
		if t == nil {
			if len(n.printed) >= maxJSFiles {
				n.res.truncated = true
				return
			}
			t = &tail{max: n.o.MaxFailureBytes}
			n.printed[file] = t
		}
		t.write(clean(ev.Message))
	case "test:summary":
		failed := ev.Success != nil && !*ev.Success
		switch {
		case ev.File != "":
			if failed && len(n.bad) < maxJSFiles {
				n.bad = append(n.bad, jsRel(n.o.Root, ev.File))
			}
		case ev.Counts != nil:
			n.summed.Tests += ev.Counts.Tests
			n.summed.Suites += ev.Counts.Suites
			n.finalSaidFail = n.finalSaidFail || failed
		}
	case "test:pass", "test:fail":
		n.test(ev)
	default:
		n.res.unparsed++
	}
}

func (n *jsNode) test(ev jsEvent) {
	suite := ev.Kind == "suite"
	if suite {
		n.seen.Suites++
	} else {
		n.seen.Tests++
	}
	file := jsRel(n.o.Root, ev.File)
	failed := ev.Type == "test:fail"
	if ev.Self {
		// The file's own event.
		if !failed {
			n.res.unparsed++
			if len(n.silent) < maxJSSilent {
				n.silent = append(n.silent, jsHead(file, 200))
			}
			return
		}
		out := ""
		// What was said of no file first: it may be of this one.
		for _, of := range []string{"", file} {
			if t := n.printed[of]; t != nil {
				out += t.String()
			}
		}
		n.res.fail(testKey{pkg: file}, jsNote(out, ev.Error, n.o.MaxFailureBytes))
		return
	}
	level := ev.Nesting
	if level < 0 || level >= maxJSNesting {
		n.res.truncated = true
		level = max(0, min(level, maxJSNesting-1))
	}
	t := &jsTree{
		name: clean(ev.Name), suite: suite, failed: failed,
		skipped:     ev.Skip || ev.Todo,
		throughSubs: ev.Failure == "subtestsFailed",
	}
	if failed {
		t.out = jsHead(ev.Error, n.o.MaxFailureBytes)
	}
	levels, ok := n.open[file]
	if !ok {
		n.files = append(n.files, file)
	}
	for len(levels) <= level+1 {
		levels = append(levels, nil)
	}
	t.children, levels[level+1] = levels[level+1], nil
	levels[level] = append(levels[level], t)
	n.open[file] = levels
	n.waiting++
	// A test of the outermost level holds all that waited, and one past
	// the bound is not held back.
	if level == 0 || n.waiting > maxJSTests {
		n.flush(file)
	}
}

// flush names and records the tests of a file that wait.
func (n *jsNode) flush(file string) {
	for _, level := range n.open[file] {
		for _, t := range level {
			n.walk(file, "", t)
		}
	}
	n.open[file] = n.open[file][:0]
}

// walk records a test and those in it, and reports whether any failed.
func (n *jsNode) walk(file, prefix string, t *jsTree) bool {
	n.waiting--
	name := prefix + t.name
	// Names are bounded, so that deep nesting does not multiply them.
	below := jsHead(name, 4096) + " > "
	under := false
	for _, c := range t.children {
		under = n.walk(file, below, c) || under
	}
	own := t.failed && !(t.throughSubs && under)
	k := testKey{file, name}
	if t.suite {
		switch {
		case own && !t.skipped:
			n.res.add(k, jsRec{outcome: jsFail, own: true, out: t.out})
		case t.skipped && len(t.children) == 0:
			n.res.add(k, jsRec{outcome: jsSkip})
		}
		return under || t.failed
	}
	switch {
	case t.skipped:
		n.res.add(k, jsRec{outcome: jsSkip, ran: true})
		return under
	case t.failed:
		n.res.add(k, jsRec{outcome: jsFail, own: own, ran: true, out: t.out})
		return true
	}
	n.res.add(k, jsRec{outcome: jsPass, ran: true})
	return under
}

// finish records what still waits and what the run as a whole says.
func (n *jsNode) finish(why func(string) string) *jsResults {
	for _, file := range n.files {
		n.flush(file)
	}
	res := n.res
	if n.lost > 0 {
		res.fail(testKey{}, why(strconv.Itoa(n.lost)+" lines of the reporter could not be read"))
	}
	if !n.ended {
		res.fail(testKey{}, why("the run was cut off: the reporter did not end"))
	}
	if n.seen.Tests < max(n.ran.Tests, n.summed.Tests) || n.seen.Suites < max(n.ran.Suites, n.summed.Suites) {
		res.fail(testKey{}, why("more tests ran than were read"))
	}
	failing := map[string]bool{}
	for i, k := range res.keys {
		if res.recs[i].outcome == jsFail {
			failing[k.pkg] = true
		}
	}
	for _, file := range n.bad {
		if !failing[file] {
			res.fail(testKey{pkg: file}, why("the file did not succeed and names no failure"))
		}
	}
	if n.finalSaidFail && res.failed() == 0 {
		res.fail(testKey{}, why("the run did not succeed and names no failure"))
	}
	if len(res.recs) == 0 {
		text := "no test was reported"
		if len(n.silent) > 0 {
			text += "; these files passed and reported none: " + strings.Join(n.silent, ", ")
		}
		res.fail(testKey{}, why(text))
	}
	return res
}
