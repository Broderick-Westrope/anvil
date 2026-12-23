// Package ghtarget works out which GitHub repositories a gh command writes
// to, so permission rules can treat the user's own repositories apart from
// everyone else's. It answers only for commands whose target it can read
// from the command alone, and gives up on anything else.
package ghtarget

import (
	"os"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"mvdan.cc/sh/v3/syntax"
)

// Repo is a GitHub repository.
type Repo struct {
	Owner string
	Name  string
}

// verbs are the gh commands this answers for, each writing only to the
// repository --repo names. Others, such as gh issue transfer or gh issue
// develop --branch-repo, can write to a second repository.
var verbs = map[string]map[string]bool{
	"pr":    {"edit": true, "ready": true, "comment": true, "review": true, "close": true, "reopen": true},
	"issue": {"create": true, "edit": true, "comment": true, "close": true, "reopen": true},
}

// apiAreas are the parts of a repository a gh api call may write to:
// issues and pull requests with their comments and reviews, not settings,
// collaborators or the repository itself.
var apiAreas = map[string]bool{"issues": true, "pulls": true}

// Repos returns the repositories cmd, a whole shell command, writes to. ok
// is false unless cmd is one plain gh call, with no chain, pipe,
// redirection, environment prefix or expansion, that is a gh pr or gh issue
// write naming its repository with --repo or -R, or a gh api call to an
// issue or pull request under repos/OWNER/REPO. A github.com URL argument
// adds its repository too, since a URL that picks the pull request can't be
// told from one in --body.
func Repos(cmd string) (repos []Repo, ok bool) {
	if host := os.Getenv("GH_HOST"); host != "" && host != "github.com" {
		return nil, false
	}
	args, ok := plainCall(cmd)
	if !ok || len(args) < 3 || args[0] != "gh" {
		return nil, false
	}
	if args[1] == "api" {
		return apiRepos(args[2:])
	}
	if !verbs[args[1]][args[2]] {
		return nil, false
	}
	return verbRepos(args[3:])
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
		if !static {
			return nil, false
		}
		args = append(args, arg)
	}
	return args, true
}

// verbRepos reads the repositories a gh pr or issue write's arguments name.
// It needs --repo or -R: without it gh picks a repository from the
// directory's git remotes, which the command alone can't show.
func verbRepos(args []string) ([]Repo, bool) {
	var repos []Repo
	named := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value, isRepoFlag, ok := repoFlag(arg)
		if !ok {
			return nil, false
		}
		if isRepoFlag {
			if i > 0 && mayTakeValue(args[i-1]) {
				// gh may read this as the previous flag's value, as in
				// --body --repo=x, and act on the directory's repository.
				return nil, false
			}
			if value == "" {
				i++
				if i == len(args) {
					return nil, false
				}
				value = args[i]
			}
			repo, ok := parseRepo(value)
			if !ok {
				return nil, false
			}
			repos = append(repos, repo)
			named = true
			continue
		}
		if repo, isURL := urlRepo(arg); isURL {
			if repo == (Repo{}) {
				return nil, false
			}
			repos = append(repos, repo)
		}
	}
	return repos, named
}

// repoFlag reads arg as gh's --repo flag the way gh's flag parser would:
// --repo, --repo=VALUE, -R, -RVALUE or -R=VALUE. value is empty when the
// value is the next argument. ok is false for a cluster of short flags
// that includes R, such as -sR, whose value this won't guess at.
func repoFlag(arg string) (value string, isRepoFlag, ok bool) {
	switch {
	case arg == "--repo" || arg == "-R":
		return "", true, true
	case strings.HasPrefix(arg, "--repo="):
		return strings.TrimPrefix(arg, "--repo="), true, true
	case strings.HasPrefix(arg, "-R"):
		return strings.TrimPrefix(arg[2:], "="), true, true
	case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "R"):
		return "", false, false
	}
	return "", false, true
}

// mayTakeValue reports whether arg is a flag that, for all this knows,
// takes the next argument as its value.
func mayTakeValue(arg string) bool {
	return strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=")
}

// apiValueFlags are the gh api flags that take a value, so the endpoint is
// the only argument that is neither a flag nor one of their values.
var apiValueFlags = map[string]bool{
	"-X": true, "--method": true, "-H": true, "--header": true,
	"-f": true, "--raw-field": true, "-F": true, "--field": true,
	"--input": true, "-q": true, "--jq": true, "-t": true, "--template": true,
	"-p": true, "--preview": true, "--cache": true, "--hostname": true,
}

// apiRepos reads the repository a gh api call's arguments write to.
func apiRepos(args []string) ([]Repo, bool) {
	var endpoints []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag, value, hasValue := strings.Cut(arg, "=")
		switch {
		case apiValueFlags[flag]:
			if !hasValue {
				i++
				if i == len(args) {
					return nil, false
				}
				value = args[i]
			}
			if flag == "--hostname" && value != "github.com" {
				return nil, false
			}
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 2:
			// A cluster such as -iH hides which flag takes a value.
			return nil, false
		case strings.HasPrefix(arg, "-"):
		default:
			endpoints = append(endpoints, arg)
		}
	}
	if len(endpoints) != 1 {
		return nil, false
	}
	repo, ok := apiRepo(endpoints[0])
	if !ok {
		return nil, false
	}
	return []Repo{repo}, true
}

// apiRepo returns the repository an endpoint under
// repos/OWNER/REPO/{issues,pulls}/ is in.
func apiRepo(endpoint string) (Repo, bool) {
	endpoint = strings.TrimPrefix(endpoint, "https://api.github.com")
	if strings.Contains(endpoint, "..") || strings.ContainsAny(endpoint, "%?#{}\\") || strings.Contains(endpoint, "//") {
		return Repo{}, false
	}
	parts := strings.Split(strings.TrimPrefix(endpoint, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" || !apiAreas[parts[3]] {
		return Repo{}, false
	}
	return parseRepo(parts[1] + "/" + parts[2])
}

// urlRepo reads the repository from an http(s) URL argument. isURL is
// false for anything else; a URL to another host gives a zero Repo.
func urlRepo(arg string) (repo Repo, isURL bool) {
	rest, found := strings.CutPrefix(arg, "https://")
	if !found {
		rest, found = strings.CutPrefix(arg, "http://")
	}
	if !found {
		return Repo{}, false
	}
	host, path, _ := strings.Cut(rest, "/")
	if host != "github.com" && host != "www.github.com" {
		return Repo{}, true
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return Repo{}, true
	}
	repo, _ = parseRepo(parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"))
	return repo, true
}

// parseRepo reads gh's OWNER/REPO or github.com/OWNER/REPO.
func parseRepo(s string) (Repo, bool) {
	parts := strings.Split(s, "/")
	if len(parts) == 3 {
		if parts[0] != "github.com" {
			return Repo{}, false
		}
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Repo{}, false
	}
	return Repo{Owner: parts[0], Name: parts[1]}, true
}
