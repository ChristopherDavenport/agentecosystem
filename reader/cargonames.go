package reader

import "strings"

// Cargo writes its headers to stderr and libtest its lines to stdout, so
// where the two are carried apart a header can come before the binary
// ahead of it has printed anything. Which header a block came under cannot
// be told as it is read. It can at the end: cargo runs every binary with a
// "Running" header before any doc tests, and both streams keep their own
// order, so the nth block that is not of doc tests is the nth such
// header's.

const maxCargoBlocks = 10000 // headers and blocks remembered to name them at the end

// What a block's test names say it is of. An empty block says nothing.
const (
	blockUnknown = iota
	blockUnit    // a binary with a "Running" header
	blockDoc     // doc tests
)

// A cargoRecord is what is kept of a finished block.
type cargoRecord struct {
	header      *cargoHeader // the one it had when it ended
	failed      bool
	kind        int
	failures    int // where its failures start and end in the summary's
	failuresEnd int
	ran, ranEnd int // and its results
}

// isDocTestName reports whether a test is named as rustdoc names one,
// "src/lib.rs - item (line 3)", which no Rust path is.
func isDocTestName(name string) bool {
	name = strings.TrimSuffix(strings.TrimSuffix(name, " - compile fail"), " - compile")
	name, ok := strings.CutSuffix(name, ")")
	if !ok {
		return false
	}
	i := strings.LastIndex(name, "(line ")
	if i < 0 {
		return false
	}
	digits := name[i+len("(line "):]
	return digits != "" && strings.Trim(digits, "0123456789") == "" && strings.Contains(name[:i], " - ")
}

// blockKind is what the names in a block say it is. Names of both kinds say
// nothing: a test can start a program that prints the other's.
func blockKind(b *cargoBlock) int {
	var unit, doc bool
	see := func(name string) {
		if isDocTestName(name) {
			doc = true
		} else {
			unit = true
		}
	}
	for _, r := range b.results {
		see(r.name)
	}
	if b.isOpen {
		see(b.open)
	}
	switch {
	case unit == doc:
		return blockUnknown
	case doc:
		return blockDoc
	}
	return blockUnit
}

func (c *cargoReader) sawHeader(h *cargoHeader) {
	list := &c.runs
	if h.crate != "" {
		list = &c.docs
	}
	if len(*list) >= maxCargoBlocks {
		c.unpaired = true
		return
	}
	*list = append(*list, h)
}

func (c *cargoReader) sawBlock(r cargoRecord) {
	if len(c.blocks) >= maxCargoBlocks {
		c.unpaired = true
		if r.failed && r.header != nil {
			r.header.failed = true
		}
		return
	}
	c.blocks = append(c.blocks, r)
}

// unitBlocks is how many of the blocks, from the first, are those of the
// "Running" headers, one each in order, or -1 when that cannot be told.
func (c *cargoReader) unitBlocks() int {
	runs, docs, blocks := len(c.runs), len(c.docs), len(c.blocks)
	if c.unpaired || runs > blocks {
		return -1
	}
	if docs == 0 {
		// A binary with its own harness prints no block, and the counts
		// then differ.
		if runs != blocks {
			return -1
		}
		return runs
	}
	// Every doc-tests header has at least one block, after all the others.
	low, high := 0, blocks-docs
	for i, b := range c.blocks {
		switch {
		case b.kind == blockUnit:
			low = i + 1
		case b.kind == blockDoc && i < high:
			high = i
		}
	}
	// Where the names leave room, the counts have to fit exactly: one block
	// for each doc-tests header. A library whose doc tests are merged can
	// have two, which could hide a binary that printed none.
	if runs < low || runs > high || low != high && (blocks-runs != docs || c.merges) {
		return -1
	}
	return runs
}

// settle names what each block reported by the header that turns out to be
// its own, and notes which headers had a failure.
func (c *cargoReader) settle() {
	units := c.unitBlocks()
	for i, b := range c.blocks {
		h := b.header
		var own *cargoHeader
		switch {
		// With one doc-tests header, a block of doc tests is its, however
		// the headers came.
		case b.kind == blockDoc && len(c.docs) == 1 && !c.unpaired:
			own = c.docs[0]
		case units < 0:
		case i < units:
			own = c.runs[i]
		case len(c.blocks)-units == len(c.docs):
			own = c.docs[i-units]
		}
		if own != nil && own != h {
			h = own
			pkg := c.name(h)
			for j := b.failures; j < b.failuresEnd; j++ {
				c.s.Failures[j].Package = pkg
			}
			for j := b.ran; j < b.ranEnd; j++ {
				c.s.Ran[j].Package = pkg
			}
		}
		if b.failed && h != nil {
			h.failed = true
		}
	}
}
