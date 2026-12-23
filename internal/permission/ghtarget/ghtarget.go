// Package ghtarget works out which GitHub repositories a gh command writes
// to, so permission rules can treat the user's own repositories apart from
// everyone else's. It answers only for commands whose target it can read
// from the command alone, using only flags it knows, and gives up on
// anything else.
package ghtarget

import (
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"mvdan.cc/sh/v3/syntax"
)

// Repo is a repository a command writes to. Host is empty when the command
// leaves it to gh's default host.
type Repo struct {
	Host  string
	Owner string
	Name  string
}

type flagKind int

const (
	boolFlag flagKind = iota + 1
	valueFlag
)

// command is a gh write this answers for: the flags it may carry besides
// --repo, and how many positional arguments (a number, URL or branch that
// picks the pull request or issue) it takes.
type command struct {
	flags      map[string]flagKind
	positional int
}

var (
	title     = map[string]flagKind{"-t": valueFlag, "--title": valueFlag}
	body      = map[string]flagKind{"-b": valueFlag, "--body": valueFlag}
	comment   = map[string]flagKind{"-c": valueFlag, "--comment": valueFlag}
	commenter = map[string]flagKind{"--edit-last": boolFlag, "--create-if-none": boolFlag, "--yes": boolFlag}
	editor    = map[string]flagKind{
		"--add-label": valueFlag, "--remove-label": valueFlag,
		"--add-assignee": valueFlag, "--remove-assignee": valueFlag,
		"-m": valueFlag, "--milestone": valueFlag, "--remove-milestone": boolFlag,
	}
)

// commands are the gh writes this answers for. Each writes only to the
// repository --repo names. Flags that reach another repository (issue
// relationships, a fork's head branch) or post a local file (--attach,
// --body-file) are left out, so a command using one isn't answered for.
var commands = map[string]command{
	"pr edit": {flags: union(title, body, editor, map[string]flagKind{
		"-B": valueFlag, "--base": valueFlag, "--add-reviewer": valueFlag, "--remove-reviewer": valueFlag,
	}), positional: 1},
	"pr ready":   {flags: map[string]flagKind{"--undo": boolFlag}, positional: 1},
	"pr comment": {flags: union(body, commenter), positional: 1},
	"pr review": {flags: union(body, map[string]flagKind{
		"-a": boolFlag, "--approve": boolFlag, "-c": boolFlag, "--comment": boolFlag,
		"-r": boolFlag, "--request-changes": boolFlag,
	}), positional: 1},
	"pr close":  {flags: comment, positional: 1},
	"pr reopen": {flags: comment, positional: 1},
	"issue create": {flags: union(title, body, map[string]flagKind{
		"-l": valueFlag, "--label": valueFlag, "-a": valueFlag, "--assignee": valueFlag,
		"-m": valueFlag, "--milestone": valueFlag,
	})},
	"issue edit":    {flags: union(title, body, editor), positional: 1},
	"issue comment": {flags: union(body, commenter), positional: 1},
	"issue close":   {flags: union(comment, map[string]flagKind{"-r": valueFlag, "--reason": valueFlag}), positional: 1},
	"issue reopen":  {flags: comment, positional: 1},
}

var repoFlags = map[string]flagKind{"-R": valueFlag, "--repo": valueFlag}

func union(sets ...map[string]flagKind) map[string]flagKind {
	all := map[string]flagKind{}
	for _, set := range sets {
		for name, kind := range set {
			all[name] = kind
		}
	}
	return all
}

// apiPaths are the endpoint shapes under repos/OWNER/REPO/ a gh api call
// may write to: a new or existing issue or pull request, its comments,
// reviews and labels, or one comment. Not merging, updating a branch,
// settings, collaborators or the repository itself.
var apiPaths = []string{
	"issues", "issues/N", "issues/N/comments", "issues/N/labels", "issues/comments/N",
	"pulls", "pulls/N", "pulls/N/comments", "pulls/N/reviews", "pulls/comments/N",
}

// apiFlags are the gh api flags this knows; --input, which sends a local
// file, isn't one. -F/--field can read a file too, so its values are
// checked.
var apiFlags = map[string]flagKind{
	"-X": valueFlag, "--method": valueFlag, "-H": valueFlag, "--header": valueFlag,
	"-f": valueFlag, "--raw-field": valueFlag, "-F": valueFlag, "--field": valueFlag,
	"-q": valueFlag, "--jq": valueFlag, "-t": valueFlag, "--template": valueFlag,
	"-p": valueFlag, "--preview": valueFlag, "--cache": valueFlag, "--hostname": valueFlag,
	"-i": boolFlag, "--include": boolFlag, "--paginate": boolFlag, "--silent": boolFlag,
	"--slurp": boolFlag, "--verbose": boolFlag,
}

// Repos returns the repositories cmd, a whole shell command, writes to. ok
// is false unless cmd is one plain gh call, with no chain, pipe,
// redirection, environment prefix or expansion, that is one of commands
// naming its repository with --repo or -R, or a gh api call to an issue or
// pull request under repos/OWNER/REPO, using only flags this knows.
func Repos(cmd string) (repos []Repo, ok bool) {
	args, ok := plainCall(cmd)
	if !ok || len(args) < 3 || args[0] != "gh" {
		return nil, false
	}
	if args[1] == "api" {
		return apiRepos(args[2:])
	}
	c, known := commands[args[1]+" "+args[2]]
	if !known {
		return nil, false
	}
	return c.repos(args[3:])
}

// plainCall returns the words of cmd when it is a single simple command
// whose every word is literal text.
func plainCall(cmd string) ([]string, bool) {
	file, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, false
	}
	stmt := file.Stmts[0]
	if stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) > 0 {
		return nil, false
	}
	call, isCall := stmt.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Assigns) > 0 {
		return nil, false
	}
	args := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		arg, static := segment.StaticWord(word)
		if !static || expands(word) {
			return nil, false
		}
		args = append(args, arg)
	}
	return args, true
}

// expands reports whether the shell would still expand word: unquoted
// braces, globs or a leading tilde, which StaticWord keeps as written.
func expands(word *syntax.Word) bool {
	for i, part := range word.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			continue
		}
		if strings.ContainsAny(lit.Value, "{}*?[") || (i == 0 && strings.HasPrefix(lit.Value, "~")) {
			return true
		}
	}
	return false
}

// parsed is one gh command's arguments read the way gh's flag parser
// (pflag) reads them.
type parsed struct {
	values     map[string][]string // Each value flag's values, by the name used.
	positional []string
}

// parse reads args against flags. ok is false for a flag not in flags, a
// bool flag given a value, a value flag with none, or "--".
func parse(args []string, flags map[string]flagKind) (p parsed, ok bool) {
	p.values = map[string][]string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var consumed bool
		switch {
		case arg == "--":
			return parsed{}, false
		case strings.HasPrefix(arg, "--"):
			consumed, ok = p.long(arg, args[i+1:], flags)
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			consumed, ok = p.short(arg, args[i+1:], flags)
		default:
			p.positional = append(p.positional, arg)
			ok = true
		}
		if !ok {
			return parsed{}, false
		}
		if consumed {
			i++
		}
	}
	return p, true
}

// long reads --name, --name=value or --name value. consumed is set when it
// took next[0] as the value.
func (p *parsed) long(arg string, next []string, flags map[string]flagKind) (consumed, ok bool) {
	name, value, hasValue := strings.Cut(arg, "=")
	switch flags[name] {
	case boolFlag:
		return false, !hasValue
	case valueFlag:
		if !hasValue {
			if len(next) == 0 {
				return false, false
			}
			value, consumed = next[0], true
		}
		p.values[name] = append(p.values[name], value)
		return consumed, true
	}
	return false, false
}

// short reads a cluster of short flags such as -ac, where a value flag
// takes the rest of the cluster (after an optional "=") or, when nothing
// is left, the next argument.
func (p *parsed) short(arg string, next []string, flags map[string]flagKind) (consumed, ok bool) {
	for j := 1; j < len(arg); j++ {
		name := "-" + arg[j:j+1]
		switch flags[name] {
		case boolFlag:
			continue
		case valueFlag:
			rest := arg[j+1:]
			value, hasValue := strings.CutPrefix(rest, "=")
			if !hasValue && rest == "" {
				if len(next) == 0 {
					return false, false
				}
				value, consumed = next[0], true
			} else if !hasValue {
				value = rest
			}
			p.values[name] = append(p.values[name], value)
			return consumed, true
		}
		return false, false
	}
	return false, true
}

// repos reads the repositories a gh pr or issue write names. It needs
// --repo or -R: without it gh picks a repository from the directory's git
// remotes, which the command alone can't show. A github.com URL that picks
// the pull request or issue wins over --repo, so it counts too.
func (c command) repos(args []string) ([]Repo, bool) {
	p, ok := parse(args, union(c.flags, repoFlags))
	if !ok || len(p.positional) > c.positional {
		return nil, false
	}
	named := append(slices.Clone(p.values["--repo"]), p.values["-R"]...)
	if len(named) == 0 {
		return nil, false
	}
	var repos []Repo
	for _, value := range named {
		repo, ok := parseRepo(value)
		if !ok {
			return nil, false
		}
		repos = append(repos, repo)
	}
	if len(p.positional) == 0 {
		return repos, true
	}
	lower := strings.ToLower(p.positional[0])
	if strings.Contains(lower, "http") || strings.Contains(lower, "://") {
		repo, ok := urlRepo(lower)
		if !ok {
			return nil, false
		}
		repos = append(repos, repo)
	}
	return repos, true
}

// apiRepos reads the repository a gh api call's arguments write to.
func apiRepos(args []string) ([]Repo, bool) {
	p, ok := parse(args, apiFlags)
	if !ok || len(p.positional) != 1 {
		return nil, false
	}
	for _, field := range append(slices.Clone(p.values["-F"]), p.values["--field"]...) {
		if strings.Contains(field, "=@") {
			// The value comes from a file nobody sees.
			return nil, false
		}
	}
	host := ""
	for _, value := range p.values["--hostname"] {
		if value != "github.com" {
			return nil, false
		}
		host = value
	}
	repo, ok := apiRepo(p.positional[0])
	if !ok {
		return nil, false
	}
	if host != "" {
		repo.Host = host
	}
	return []Repo{repo}, true
}

// apiRepo returns the repository an endpoint under one of apiPaths is in.
func apiRepo(endpoint string) (Repo, bool) {
	host := ""
	if rest, found := strings.CutPrefix(endpoint, "https://api.github.com/"); found {
		endpoint, host = "/"+rest, "github.com"
	}
	if strings.Contains(endpoint, "..") || strings.ContainsAny(endpoint, "%?#{}\\:") {
		return Repo{}, false
	}
	parts := strings.Split(strings.TrimPrefix(endpoint, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" || !slices.Contains(apiPaths, pathShape(parts[3:])) {
		return Repo{}, false
	}
	repo, ok := parseRepo(parts[1] + "/" + parts[2])
	if host != "" {
		repo.Host = host
	}
	return repo, ok
}

func pathShape(parts []string) string {
	shape := make([]string, len(parts))
	for i, part := range parts {
		switch {
		case part != "" && strings.Trim(part, "0123456789") == "":
			shape[i] = "N"
		case part == "N":
			shape[i] = "n"
		default:
			shape[i] = part
		}
	}
	return strings.Join(shape, "/")
}

// urlRepo reads a lower-cased argument that holds a URL. ok is false
// unless it is exactly an http(s) github.com repository URL.
func urlRepo(lower string) (Repo, bool) {
	rest, found := strings.CutPrefix(lower, "https://")
	if !found {
		rest, found = strings.CutPrefix(lower, "http://")
	}
	if !found {
		return Repo{}, false
	}
	host, path, _ := strings.Cut(rest, "/")
	if host != "github.com" && host != "www.github.com" {
		return Repo{}, false
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return Repo{}, false
	}
	repo, ok := parseRepo(parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"))
	repo.Host = "github.com"
	return repo, ok
}

// parseRepo reads gh's OWNER/REPO or github.com/OWNER/REPO.
func parseRepo(s string) (Repo, bool) {
	parts := strings.Split(s, "/")
	host := ""
	if len(parts) == 3 {
		if parts[0] != "github.com" {
			return Repo{}, false
		}
		host, parts = parts[0], parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Repo{}, false
	}
	return Repo{Host: host, Owner: parts[0], Name: parts[1]}, true
}
