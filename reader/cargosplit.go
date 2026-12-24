package reader

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Cargo writes each line of its own to stderr whole, and libtest its lines
// to stdout. A container that carries the two apart can put one of cargo's,
// with its newline, in the middle of one of libtest's:
//
//	test a ...      Running tests/b.rs (target/debug/deps/b-1111)
//	ok
//
// Cargo's line is taken out and the two halves joined, where it can be told
// from what a test printed: a header names a binary or a library that a
// message of cargo's named, and the lines of cargolate.go have their whole form
// and their place.

const (
	maxCargoTries  = 1000     // lines tried as the rest of a cut message
	maxCargoJoined = 64 << 20 // bytes of messages joined and checked, in all
)

// cargoFailedRE is cargo's word that tests failed, at the end of a line.
var cargoFailedRE = regexp.MustCompile("error: (?:(?:test|doctest) failed, to rerun pass `[^`]*`|\\d+ targets? failed:)$")

// cargoPadded are the starts of cargo's progress lines: the word at the
// right of twelve columns.
var cargoPadded = func() []string {
	var out []string
	for word := range cargoStatus {
		out = append(out, strings.Repeat(" ", max(0, 12-len(word)))+word+" ")
	}
	return out
}()

// takeApart handles a line that a line of cargo's ends after other text,
// and says whether it was one.
func (c *cargoReader) takeApart(line string) bool {
	if i, h := c.gluedHeader(line); h != nil {
		c.hold(line[:i])
		c.all.write(clean(line[i:]) + "\n")
		c.header(h)
		return true
	}
	if c.takeLate(line) {
		return true
	}
	// After other text, the words are taken as cargo's wherever they are:
	// where a test printed them, only its text is the shorter for it.
	if len(c.binaries) > 0 {
		if at := cargoFailedRE.FindStringIndex(line); at != nil && at[0] > 0 {
			c.hold(line[:at[0]])
			c.cutByError = len(c.held) > 0
			c.all.write(clean(line[at[0]:]) + "\n")
			c.errorLine = true
			if m := rerunRE.FindStringSubmatch(line[at[0]:]); m != nil {
				c.rerun(m[1])
			}
			return true
		}
	}
	return false
}

// gluedHeader finds a header that ends a line after other text, and where it
// starts. Without the messages that name what was built there is none.
func (c *cargoReader) gluedHeader(line string) (int, *cargoHeader) {
	for _, status := range []string{"     Running ", "   Doc-tests "} {
		i := strings.LastIndex(line, status)
		if i <= 0 {
			continue
		}
		h := parseCargoHeader(line[i:])
		if h == nil {
			continue
		}
		var known bool
		if h.crate != "" {
			_, known = c.libraries[h.crate]
		} else {
			_, known = c.binaries[h.binary]
		}
		if known {
			return i, h
		}
	}
	return 0, nil
}

// cargoStart is where what cargo writes to stderr begins in a line that
// does not begin with it, or -1: a progress line, a header, or the start of
// a diagnostic.
func cargoStart(line string) int {
	at := -1
	see := func(mark string) {
		if i := strings.Index(line, mark); i > 0 && (at < 0 || i < at) {
			at = i
		}
	}
	for _, mark := range cargoPadded {
		see(mark)
	}
	for _, mark := range []string{"warning: ", "warning[", "error: ", "error["} {
		see(mark)
	}
	return at
}

// cutMessage takes a line while cargo's JSON messages are still coming, and
// says whether it was part of one that cargo's stderr had cut: losing such a
// message can lose the name of a binary. What is cargo's is handled, and the
// message is held until a line completes it. No test has run yet, so none
// of this can be a test's text.
func (c *cargoReader) cutMessage(line string) bool {
	if c.built || c.block != nil {
		return false
	}
	held := len(c.partial)
	if held == 0 && (!strings.HasPrefix(line, "{") || json.Valid([]byte(line))) {
		return false
	}
	// A line that begins with cargo's own words is none of the message's.
	if held > 0 && isStderrLine(line) {
		return false
	}
	piece, rest := line, ""
	if at := cargoStart(line); at >= 0 {
		piece, rest = line[:at], line[at:]
	}
	if held == 0 && rest == "" {
		return false // broken in a way that is not read
	}
	c.partial = append(c.partial, piece...)
	if c.joined += len(c.partial); c.joined > maxCargoJoined {
		c.dropPartial()
		return false
	}
	switch {
	case strings.HasSuffix(piece, "}") && json.Valid(c.partial):
		message := string(c.partial)
		c.dropPartial()
		c.whole(message, false)
	case rest == "":
		// Not the rest of it: a line of a diagnostic, most likely.
		c.partial = c.partial[:held]
		if c.tries++; c.tries >= maxCargoTries {
			c.dropPartial()
		}
		return false
	case len(c.partial) > c.o.MaxLineBytes:
		c.s.Unparsed++
		c.dropPartial()
	}
	if rest != "" {
		c.whole(rest, false)
	}
	return true
}

func (c *cargoReader) dropPartial() { c.partial, c.tries = c.partial[:0], 0 }

// hold keeps the start of a cut line for the rest of it. No more is kept
// than a line may be.
func (c *cargoReader) hold(start string) {
	c.held = append(c.held, start...)
	if len(c.held) > c.o.MaxLineBytes {
		c.s.Unparsed++
		c.release()
	}
}

// release reads what is held as a line: its rest is not coming.
func (c *cargoReader) release() {
	if len(c.held) == 0 {
		return
	}
	line := string(c.held)
	c.held, c.cutByError = c.held[:0], false
	c.whole(line, false)
}
