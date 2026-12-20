// Package project is a project's own file, workspace.md, as plain data: the
// checks it adds, the compose file its services come from and the language
// servers it names, with the validation every harness applies, the naming of
// the checks of a file below the root, and the merge with the checks an
// ecosystem ships. It reads no file and runs nothing: the file's YAML is read
// by the nested module workspacemd, and what it returns is a File.
//
// The design is "Where a machine's rules come from: workspace.md" in
// ../agentworkspace/docs/proposals/behaviours.md. A project file may set only
// a closed list of parts; nothing in it runs on the host or reaches outside
// the place. Every message here names the file, the check and the key, and
// never quotes a value: the file is a project's text and may hold anything.
package project

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/naming"
	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// FileName is the name of a project's file.
const FileName = "workspace.md"

// A File is one workspace.md.
type File struct {
	// Path is the file's slash path within the tree: "workspace.md" or
	// "web/workspace.md".
	Path string `json:"path"`
	// Hash is the SHA-256, in hex, of the whole file's bytes.
	Hash   string  `json:"hash"`
	Checks []Check `json:"checks,omitempty"`
	// ServicesFile is the compose file as written, relative to the file's
	// directory. Only the root file may name one.
	ServicesFile string `json:"services_file,omitempty"`
	// LanguageServers are read and validated; nothing uses them yet.
	LanguageServers []LanguageServer `json:"language_servers,omitempty"`
	// Body is the Markdown after the front matter: the project's own text,
	// context for the model and nothing that decides.
	Body string `json:"body,omitempty"`
}

// A Check is a project's own check.
type Check struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Build and Run are lists of commands, each an argument list.
	Build [][]string `json:"build,omitempty"`
	Run   [][]string `json:"run"`
	// Dir is relative to the file's directory; "" is that directory.
	Dir            string            `json:"dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	Reader         string            `json:"reader,omitempty"`
	Restore        []string          `json:"restore,omitempty"`
	Remove         []string          `json:"remove,omitempty"`
	Services       []string          `json:"services,omitempty"`
}

// A LanguageServer is the command a project names for an ecosystem.
type LanguageServer struct {
	Ecosystem string   `json:"ecosystem"`
	Command   []string `json:"command"`
}

// Options bounds Validate. A zero field takes its default.
type Options struct {
	// MaxTimeoutSeconds is the longest timeout a check may ask for: 1800.
	MaxTimeoutSeconds int
	// MaxChecks is how many checks a file may hold: 32.
	MaxChecks int
	// MaxBodyBytes is how much of the body is kept: 4096.
	MaxBodyBytes int
	// Readers are the reader names a check may use; default reader.Names().
	Readers []string
}

func (o Options) withDefaults() Options {
	if o.MaxTimeoutSeconds <= 0 {
		o.MaxTimeoutSeconds = 1800
	}
	if o.MaxChecks <= 0 {
		o.MaxChecks = 32
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = 4096
	}
	if o.Readers == nil {
		o.Readers = reader.Names()
	}
	return o
}

var (
	// NameRE is what a check's name in a file must match.
	NameRE    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	svcRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// envReserved are variable names, upper case, that a check may not set, and
// envReservedPrefixes the prefixes: each changes how the docker client, the
// C library or a toolchain (its proxy, registry or version) runs. It is the list agentworkspace's container package
// keeps for a secret's name, copied here since this module does not import
// that package. A name is checked in either case.
var (
	envReserved = []string{
		"PATH", "HOME", "TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "GLIBC_TUNABLES", "HOSTALIASES", "LOCALDOMAIN", "RES_OPTIONS", "BASH_ENV",
		"GOFLAGS", "GOTOOLCHAIN", "GOPROXY", "GONOPROXY", "GOENV", "GOSUMDB", "GONOSUMDB", "GONOSUMCHECK",
		"GOPRIVATE", "GOINSECURE", "GOWORK", "CARGO_HOME", "RUSTUP_TOOLCHAIN", "NPM_CONFIG_REGISTRY",
		"PIP_INDEX_URL", "UV_INDEX_URL",
	}
	envReservedPrefixes = []string{"DOCKER_", "LD_", "DYLD_", "SSH_", "XDG_", "GODEBUG", "NPM_CONFIG_"}
)

func reservedEnv(name string) bool {
	up := strings.ToUpper(name)
	return slices.Contains(envReserved, up) ||
		slices.ContainsFunc(envReservedPrefixes, func(p string) bool { return strings.HasPrefix(up, p) })
}

// relDir reports whether p is a relative, clean path that stays inside its
// directory; "" is allowed by the caller, not here.
func relDir(p string) bool {
	if p == "" || strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') || path.IsAbs(p) {
		return false
	}
	if path.Clean(p) != p || p == "." {
		return false
	}
	return p != ".." && !strings.HasPrefix(p, "../")
}

// Validate checks the file against the rules and returns every problem
// joined, none quoting a value. It also changes the file: a check whose
// timeout is over the cap is dropped with a note (that check alone is
// refused, not the file), a services file named by a nested file is dropped
// with a note, and a body over the bound is cut at a line end with a note.
// A file with an error is not to be used.
func (f *File) Validate(o Options) (notes []string, err error) {
	o = o.withDefaults()
	fp := naming.SafePath(f.Path)
	var errs []error
	bad := func(where, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s: %s", fp, where, fmt.Sprintf(format, args...)))
	}
	if len(f.Checks) > o.MaxChecks {
		bad("checks", "more than %d checks", o.MaxChecks)
	}
	seen := map[string]bool{}
	kept := f.Checks[:0:0]
	for i, c := range f.Checks {
		where := "checks.<unnamed>"
		if NameRE.MatchString(c.Name) {
			where = "checks." + c.Name
			if seen[c.Name] {
				bad(where, "name appears twice")
			}
			seen[c.Name] = true
		} else {
			where = fmt.Sprintf("checks[%d]", i)
			bad(where, "name is not a check name (a lowercase letter, then lowercase letters, digits and dashes, at most 40 characters)")
		}
		if c.TimeoutSeconds > o.MaxTimeoutSeconds {
			notes = append(notes, fmt.Sprintf("%s: %s: timeout: over the limit of %d seconds; this check is not offered", fp, where, o.MaxTimeoutSeconds))
			continue
		}
		validateCheck(c, where, FileDir(*f), o, bad)
		kept = append(kept, c)
	}
	f.Checks = kept
	if f.ServicesFile != "" {
		switch {
		case path.Dir(f.Path) != ".":
			notes = append(notes, fmt.Sprintf("%s: services.file: only the root %s may name a compose file; ignored", fp, FileName))
			f.ServicesFile = ""
		case !relDir(f.ServicesFile):
			bad("services.file", "must be a relative path inside the project, clean, with no '..'")
		}
	}
	langs := map[string]bool{}
	for i, l := range f.LanguageServers {
		where := fmt.Sprintf("language_servers[%d]", i)
		if l.Ecosystem == "" || strings.ContainsRune(l.Ecosystem, 0) {
			bad(where, "ecosystem is empty or holds a NUL")
		} else if langs[l.Ecosystem] {
			bad(where, "ecosystem appears twice")
		}
		langs[l.Ecosystem] = true
		if len(l.Command) == 0 || l.Command[0] == "" {
			bad(where+".command", "must be a non-empty argument list")
		}
		for _, a := range l.Command {
			if strings.ContainsRune(a, 0) {
				bad(where+".command", "an argument holds a NUL")
				break
			}
		}
	}
	if len(f.Body) > o.MaxBodyBytes {
		f.Body = clipLines(f.Body, o.MaxBodyBytes)
		notes = append(notes, fmt.Sprintf("%s: body: longer than %d bytes; cut at a line end", fp, o.MaxBodyBytes))
	}
	return notes, errors.Join(errs...)
}

func validateCheck(c Check, where, fileDir string, o Options, bad func(where, format string, args ...any)) {
	cmds := func(key string, list [][]string, required bool) {
		if len(list) == 0 {
			if required {
				bad(where+"."+key, "is required and must hold at least one command")
			}
			return
		}
		for i, argv := range list {
			if len(argv) == 0 || argv[0] == "" {
				bad(where+"."+key, "command %d is empty", i+1)
				continue
			}
			for _, a := range argv {
				if strings.ContainsRune(a, 0) {
					bad(where+"."+key, "command %d holds a NUL", i+1)
					break
				}
			}
		}
	}
	cmds("run", c.Run, true)
	cmds("build", c.Build, false)
	if c.Dir != "" && !relDir(c.Dir) {
		bad(where+".dir", "must be a relative path inside the file's directory, clean, with no '..'")
	}
	for k, v := range c.Env {
		switch {
		case !envNameRE.MatchString(k):
			bad(where+".env", "a name is not a valid variable name")
		case reservedEnv(k):
			bad(where+".env."+naming.SafeKey(k), "a variable that changes how the runtime or a toolchain is set up; not allowed")
		case strings.ContainsRune(v, 0):
			bad(where+".env."+naming.SafeKey(k), "value holds a NUL")
		}
	}
	if c.TimeoutSeconds < 0 {
		bad(where+".timeout", "must not be negative")
	}
	if c.Reader != "" && !slices.Contains(o.Readers, c.Reader) {
		bad(where+".reader", "not the name of a reader (%s)", strings.Join(o.Readers, ", "))
	}
	pats := func(key string, list []string) {
		for i, p := range list {
			if _, err := agentworkspace.ParseRestore(p); err != nil {
				bad(where+"."+key, "pattern %d is not a pattern of the restore grammar", i+1)
			}
		}
	}
	pats("restore", c.Restore)
	pats("remove", c.Remove)
	if fileDir != "" {
		// A nested file's remove pattern must stay under the file's
		// directory: a wide one would delete files of other projects. A
		// wide restore only restores more, so it stays allowed.
		for i, p := range c.Remove {
			if _, err := agentworkspace.ParseRestore(p); err != nil {
				continue
			}
			if _, wide := naming.MovePattern(p, fileDir); wide {
				bad(where+".remove", "pattern %d would match outside the file's directory; a nested file's remove patterns must be literal paths or dir/**", i+1)
			}
		}
	}
	if d := c.Description; len(d) > 200 {
		bad(where+".description", "longer than 200 bytes")
	} else if strings.ContainsFunc(d, badDescRune) {
		bad(where+".description", "holds a control, formatting or line-separator character")
	}
	svc := map[string]bool{}
	for i, s := range c.Services {
		if !svcRE.MatchString(s) {
			bad(where+".services", "entry %d is not a service name", i+1)
		} else if svc[s] {
			bad(where+".services", "entry %d repeats an earlier one", i+1)
		}
		svc[s] = true
	}
}

// badDescRune is a rune a description may not hold: a control character, a
// Unicode format character (bidi controls, zero-width joiners) or a line or
// paragraph separator.
func badDescRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// Definitive reports whether a run of the check protects anything: it has
// restore patterns. A caller reports a check that restores nothing as not
// definitive, and why.
func (c Check) Definitive() bool { return len(c.Restore) > 0 }

// Plan is the check as a plan for the maker. Whether the check is definitive
// must be read from Check.Definitive, never from the plan's Restore: Plan
// always adds **/workspace.md to it. fileDir is the directory of the
// file that holds it ("" for the root file). Every command's Dir is under
// fileDir. A nested file's restore and remove patterns are moved under its
// directory where the pattern grammar allows (a literal path or dir/**); a
// pattern that matches at any depth (**/name, **/glob, **/dir/**) cannot be
// limited to a directory and is kept as written, so it also covers matching
// files outside it. Every workspace.md is restored from the pin whatever the
// check says.
func (c Check) Plan(fileDir string) agentworkspace.Plan {
	dir := path.Join(fileDir, c.Dir)
	if dir == "." {
		dir = ""
	}
	cmds := func(list [][]string) []agentworkspace.PlanCommand {
		var out []agentworkspace.PlanCommand
		for _, argv := range list {
			pc := agentworkspace.PlanCommand{Argv: slices.Clone(argv), Dir: dir}
			if len(c.Env) > 0 {
				pc.Env = make(map[string]string, len(c.Env))
				for k, v := range c.Env {
					pc.Env[k] = v
				}
			}
			out = append(out, pc)
		}
		return out
	}
	move := func(list []string) []string {
		var out []string
		for _, p := range list {
			if fileDir != "" {
				p, _ = moveUnder(p, fileDir)
			}
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	restore := move(c.Restore)
	if all := "**/" + FileName; !slices.Contains(restore, all) {
		restore = append(restore, all)
	}
	return agentworkspace.Plan{
		Build:          cmds(c.Build),
		Run:            cmds(c.Run),
		Restore:        restore,
		Remove:         move(c.Remove),
		TimeoutSeconds: c.TimeoutSeconds,
		Services:       slices.Clone(c.Services),
	}
}
