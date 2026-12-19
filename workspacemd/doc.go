// Package workspacemd reads a project's workspace.md into the plain data of
// package project (project.File) and refuses what it cannot carry exactly.
//
// The file is Markdown with front matter, as an Agent Skill's SKILL.md is:
// the first line is exactly "---" and the front matter runs to the next line
// that is exactly "---"; the rest is the body. A file with no front matter
// is a body and nothing else, not an error; a fence that is never closed is
// refused.
//
// The rule is a closed list, as the compose reader's (agentworkspace's
// compose package). The front matter is parsed as YAML into nodes and
// walked; nothing is decoded into a struct, and nothing is run or
// interpolated: a "$" is passed through as written, since the values are
// argument lists and not shell.
//
// Honoured, at the top level: checks, services and language_servers.
//
//   - checks: a mapping of name to a mapping of description (a string), build
//     and run (one command as a list of strings, or a list of such lists; a
//     plain string is refused), dir, env (a mapping of name to a scalar),
//     timeout (a duration such as 90s or 5m, or an integer of seconds),
//     reader, restore and remove (lists of strings), services (a list of
//     strings).
//   - services: a mapping with one key, file.
//   - language_servers: a mapping of ecosystem to a mapping with one key,
//     command, a list of strings.
//
// Every other key, at any level, is refused with "not a key this reader
// knows", or with a reason where a person might try it: image, network,
// hosts, fetch, caches, secrets, limits and the like are "not something a
// project file may set"; baseline and carry are "not built yet". The file is
// refused as a whole, with every refusal in one error, if it holds more than
// one document, an alias, an anchor, a merge key, a custom tag, a key that
// is not a string, a repeated key, nesting deeper than 16, or more than
// MaxInputBytes.
//
// An error names the file, the key path and the line, and never quotes a
// value from the file. The values are checked by project.File.Validate,
// which Read calls.
package workspacemd
