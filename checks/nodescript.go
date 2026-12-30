package checks

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The reader of a package.json "test" script. A script is read as text and
// never run; it is understood only when it is one call of a runner with
// arguments on a closed list, so that what is derived from it does what it
// did and nothing else.

const maxScriptBytes = 4096

// The runners a script may call.
const (
	runnerVitest = "vitest"
	runnerJest   = "jest"
	runnerNode   = "node"
)

// A nodeScript is an understood test script.
type nodeScript struct {
	runner string
	env    map[string]string // the NAME=value words before the runner
	// args are the words for the runner that are kept, in their order. For
	// node they hold "--test", at testAt.
	args    []string
	testAt  int
	paths   []string // the arguments that are no option
	configs []string // the values of --config
	root    string   // the value of vitest's --root
}

// What is done with an option.
type scriptOption int

const (
	optionUnknown scriptOption = iota
	optionKeptValue
	optionKept
	optionDroppedValue
	optionDropped
	optionDroppedNumber // a switch that may be followed by a number
)

var toolOptions = map[string]scriptOption{
	"--config": optionKeptValue, "-c": optionKeptValue, "--project": optionKeptValue, "--root": optionKeptValue,
	"--dir": optionKeptValue, "--environment": optionKeptValue, "--maxWorkers": optionKeptValue,
	"--pool": optionKeptValue, "--testTimeout": optionKeptValue,
	"--passWithNoTests": optionKept, "--runInBand": optionKept, "-i": optionKept,
}

var nodeOptions = map[string]scriptOption{
	"--import": optionKeptValue, "--require": optionKeptValue, "-r": optionKeptValue, "--loader": optionKeptValue,
	"--experimental-loader": optionKeptValue, "--conditions": optionKeptValue, "-C": optionKeptValue,
	"--env-file": optionKeptValue, "--test-concurrency": optionKeptValue, "--test-timeout": optionKeptValue,
	"--experimental-strip-types": optionKept, "--experimental-transform-types": optionKept,
	"--experimental-vm-modules": optionKept, "--experimental-test-module-mocks": optionKept,
	"--no-warnings": optionKept, "--test-force-exit": optionKept,
}

// droppedOptions say how a run prints, which the derived command decides.
var droppedOptions = map[string]scriptOption{
	"--reporter": optionDroppedValue, "--reporters": optionDroppedValue, "--outputFile": optionDroppedValue,
	"--test-reporter": optionDroppedValue, "--test-reporter-destination": optionDroppedValue,
	"--run": optionDropped, "--silent": optionDropped, "--verbose": optionDropped, "--color": optionDropped,
	"--coverage": optionDropped,
}

// What each runner takes beside what they share: switches that change how a
// run goes or prints, and not which tests there are. Those that write
// snapshots, watch, or stop at a failure are left out of the command, so that
// a changed snapshot fails and every test runs.
var runnerOptions = map[string]map[string]scriptOption{
	runnerVitest: {
		"--no-file-parallelism": optionKept, "--fileParallelism": optionKept,
		// It adds the type tests to the others.
		"--typecheck": optionKept,
		"--no-watch":  optionDropped, "--no-coverage": optionDropped, "--hideSkippedTests": optionDropped,
		"-u": optionDropped, "--update": optionDropped, "--bail": optionDroppedNumber,
	},
	runnerJest: {
		"--forceExit": optionKept, "--detectOpenHandles": optionKept, "--no-cache": optionKept,
		// --ci fails on a missing snapshot: the script's to say, and not added.
		"--ci": optionKept, "--no-coverage": optionDropped, "--watch": optionDropped, "--watchAll": optionDropped, "--colors": optionDropped,
		"--logHeapUsage": optionDropped, "-u": optionDropped, "--updateSnapshot": optionDropped,
		"--bail": optionDroppedNumber, "-b": optionDroppedNumber,
	},
}

// vitestSubcommands run something else than the tests once, and are not
// filters.
var vitestSubcommands = []string{"bench", "dev", "init", "list", "related", "typecheck"}

// word keeps a word of a script short enough to be shown.
func word(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return fmt.Sprintf("%q", s)
}

// A shellWord is one word of a script. glob says it holds a pattern
// character outside quotes, which the shell would have matched against the
// files there are.
type shellWord struct {
	text string
	glob bool
}

// shellWords splits a script as a shell would split one command, and
// refuses whatever a shell would do more with.
func shellWords(s string) ([]shellWord, error) {
	var words []shellWord
	var b strings.Builder
	in, glob := false, false // a word has begun; it has a bare pattern character
	end := func() {
		if in {
			words = append(words, shellWord{b.String(), glob})
			b.Reset()
			in, glob = false, false
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ' ' || c == '\t':
			end()
		case c == '\'' || c == '"':
			n := strings.IndexByte(s[i+1:], c)
			if n < 0 {
				return nil, errors.New("a quote in it does not close")
			}
			quoted := s[i+1 : i+1+n]
			if c == '"' && strings.ContainsAny(quoted, "$`\\") {
				return nil, errors.New("it has a word the shell would change")
			}
			b.WriteString(quoted)
			in = true
			i += n + 1
		case strings.IndexByte("&|;<>()$`\\\n\r\x00", c) >= 0 || !in && (c == '#' || c == '~'):
			return nil, fmt.Errorf("it is more than one command, or uses the shell: %s", word(string(c)))
		default:
			b.WriteByte(c)
			in = true
			glob = glob || c == '*' || c == '?' || c == '['
		}
	}
	end()
	return words, nil
}

// assignment splits a NAME=value word.
func assignment(w string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(w, "=")
	if !ok || name == "" || name[0] >= '0' && name[0] <= '9' {
		return "", "", false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c == '-' || !isBareKeyByte(c) {
			return "", "", false
		}
	}
	return name, value, true
}

// readScript reads a test script, or says why it is not understood.
func readScript(script string) (nodeScript, error) {
	var s nodeScript
	if len(script) > maxScriptBytes {
		return s, errors.New("it is too long")
	}
	words, err := shellWords(script)
	if err != nil {
		return s, err
	}
	words = withoutNpx(s.assignments(words))
	// cross-env only sets what stands before the command.
	if len(words) > 0 && words[0].text == "cross-env" {
		words = withoutNpx(s.assignments(words[1:]))
	}
	if len(words) == 0 {
		return s, errors.New("it calls no runner")
	}
	switch name := words[0].text; name {
	case runnerVitest, runnerJest, runnerNode:
		s.runner = name
	default:
		return s, fmt.Errorf("it calls %s, not vitest, jest or node --test", word(name))
	}
	if err := s.arguments(words[1:]); err != nil {
		return s, err
	}
	if s.runner == runnerNode {
		return s, s.nodeTest()
	}
	return s, nil
}

// assignments takes the NAME=value words a command begins with, and gives
// the rest.
func (s *nodeScript) assignments(words []shellWord) []shellWord {
	for len(words) > 0 {
		name, value, ok := assignment(words[0].text)
		if !ok {
			break
		}
		if s.env == nil {
			s.env = map[string]string{}
		}
		s.env[name] = value
		words = words[1:]
	}
	return words
}

func withoutNpx(words []shellWord) []shellWord {
	if len(words) > 0 && words[0].text == "npx" {
		return words[1:]
	}
	return words
}

// nodeTest holds a node script to being a run of node's test runner whose
// events are all its own.
func (s *nodeScript) nodeTest() error {
	if s.testAt < 0 {
		return errors.New("it runs node without --test")
	}
	// Without these a test cannot print what is taken for the reporter's line.
	if v := s.env["NODE_OPTIONS"]; strings.Contains(v, "test-isolation") || strings.Contains(v, "test-reporter") {
		return errors.New("its NODE_OPTIONS set the reporter or the isolation")
	}
	return nil
}

func (s *nodeScript) arguments(words []shellWord) error {
	s.testAt = -1
	options := toolOptions
	if s.runner == runnerNode {
		options = nodeOptions
	}
	positional := 0
	for i := 0; i < len(words); i++ {
		w := words[i].text
		if !strings.HasPrefix(w, "-") {
			// The shell would have put files in its place; node takes the
			// pattern itself.
			if words[i].glob && s.runner != runnerNode {
				return unquotedGlob(w)
			}
			positional++
			if s.runner == runnerVitest && positional == 1 {
				if w == "run" || w == "watch" {
					continue
				}
				if slices.Contains(vitestSubcommands, w) {
					return fmt.Errorf("it runs vitest %s", word(w))
				}
			}
			// For node, what follows the first path goes to the test file.
			if s.runner == runnerNode && s.testAt < 0 {
				return fmt.Errorf("it gives node the file %s before --test", word(w))
			}
			s.args, s.paths = append(s.args, w), append(s.paths, w)
			continue
		}
		if s.runner == runnerNode && w == "--test" {
			s.testAt = len(s.args)
			s.args = append(s.args, w)
			continue
		}
		name, value, joined := strings.Cut(w, "=")
		kind := options[name]
		if kind == optionUnknown {
			kind = droppedOptions[name]
		}
		if kind == optionUnknown {
			kind = runnerOptions[s.runner][name]
		}
		// vitest run does not watch; only a script that says so is read.
		if s.runner == runnerVitest && name == "--watch" && (value == "false" || !joined && i+1 < len(words) && words[i+1].text == "false") {
			kind = optionDropped
		}
		if strings.HasPrefix(name, "--coverage.") {
			kind = optionDroppedValue
			// Some are switches: what starts an option is no value.
			if !joined && (i+1 >= len(words) || strings.HasPrefix(words[i+1].text, "-")) {
				kind = optionDropped
			}
		}
		taken := []string{w}
		switch kind {
		case optionUnknown:
			return fmt.Errorf("it has the argument %s, which is not known", word(w))
		case optionKeptValue, optionDroppedValue:
			if joined {
				break
			}
			if i+1 >= len(words) || strings.HasPrefix(words[i+1].text, "-") {
				return fmt.Errorf("it gives %s no value", word(w))
			}
			i++
			value = words[i].text
			if kind == optionKeptValue && words[i].glob && s.runner != runnerNode {
				return unquotedGlob(value)
			}
			taken = append(taken, value)
			// jest reads every word after --reporters as a reporter.
			if s.runner == runnerJest && name == "--reporters" && i+1 < len(words) && !strings.HasPrefix(words[i+1].text, "-") {
				return errors.New("it gives --reporters more than one word")
			}
		case optionKept, optionDropped, optionDroppedNumber:
			if !joined && i+1 < len(words) && (words[i+1].text == "true" || words[i+1].text == "false" || kind == optionDroppedNumber && isNumber(words[i+1].text)) {
				i++
				taken = append(taken, words[i].text)
			}
		}
		if kind == optionDropped || kind == optionDroppedValue || kind == optionDroppedNumber {
			continue
		}
		s.args = append(s.args, taken...)
		switch name {
		case "--config", "-c":
			if s.runner != runnerNode {
				s.configs = append(s.configs, value)
			}
		case "--root":
			s.root = value
		}
	}
	return nil
}

func unquotedGlob(w string) error {
	return fmt.Errorf("it gives %s without quotes, which the shell would have replaced with file names", word(w))
}

// workspaceFlags send an npm or pnpm command to the members of a workspace.
var workspaceFlags = []string{"--filter", "--recursive", "--workspace", "--workspaces", "-r"}

// callsMembers says whether a script is one npm or pnpm command that goes to
// the workspace, and so does nothing but call the members' scripts.
func callsMembers(script string) bool {
	words, err := shellWords(script)
	if err != nil {
		return false
	}
	for len(words) > 0 {
		if _, _, ok := assignment(words[0].text); !ok {
			break
		}
		words = words[1:]
	}
	if len(words) == 0 || words[0].text != "npm" && words[0].text != "pnpm" {
		return false
	}
	for _, w := range words[1:] {
		name, _, _ := strings.Cut(w.text, "=")
		switch {
		case name == "--":
			return false // what follows is the script's, not the manager's
		// -w is npm's --workspace; to pnpm it is the workspace's root.
		case slices.Contains(workspaceFlags, name) || name == "-w" && words[0].text == "npm":
			return true
		}
	}
	return false
}

func isNumber(w string) bool {
	_, err := strconv.Atoi(w)
	return err == nil
}
