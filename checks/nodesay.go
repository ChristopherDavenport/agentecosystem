package checks

import (
	"fmt"
	"slices"
	"strings"
)

// The notes and reasons of a Node check. A workspace can have a hundred
// packages with one thing to say of each, so each thing is said once, with
// the packages it is of.

// place stands in a message for the package, or the packages, it is of.
const place = "\x00"

const maxPlacesNamed = 3

type saying struct {
	one, many string
	dirs      []string
}

// sayings are kept in the order they were first said.
type sayings struct {
	list []*saying
	by   map[string]*saying
}

// say adds what is to be said of a directory: one, when it is the only one it
// is said of, else many, which is also what tells the same thing apart.
func (s *sayings) say(dir, one, many string) {
	if s.by == nil {
		s.by = map[string]*saying{}
	}
	said := s.by[many]
	if said == nil {
		said = &saying{one: one, many: many}
		s.by[many], s.list = said, append(s.list, said)
	}
	if !slices.Contains(said.dirs, dir) {
		said.dirs = append(said.dirs, dir)
	}
}

// lines are the messages, a bounded number of them.
func (s *sayings) lines() []string {
	var out []string
	for i, said := range s.list {
		if i == maxExpectNotes {
			return append(out, fmt.Sprintf("and %d more", len(s.list)-i))
		}
		if len(said.dirs) == 1 {
			out = append(out, strings.Replace(said.one, place, dirName(said.dirs[0]), 1))
			continue
		}
		out = append(out, strings.Replace(said.many, place, places(said.dirs), 1))
	}
	return out
}

// places names the first few of several packages and counts the rest.
func places(dirs []string) string {
	var named []string
	for _, d := range dirs[:min(len(dirs), maxPlacesNamed)] {
		named = append(named, dirName(d))
	}
	list := strings.Join(named, ", ")
	if more := len(dirs) - len(named); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("%d packages (%s)", len(dirs), list)
}
