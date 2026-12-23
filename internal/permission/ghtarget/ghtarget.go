// Package ghtarget works out which GitHub repositories a gh command acts
// on, so permission rules can treat the user's own repositories apart from
// everyone else's.
package ghtarget

import (
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"mvdan.cc/sh/v3/syntax"
)

// Repo is a GitHub repository.
type Repo struct {
	Owner string
	Name  string
}

// Remote is one git remote of the directory a command runs in.
type Remote struct {
	Name string
	URL  string
	// Resolved is the remote's gh-resolved setting, which `gh repo
	// set-default` writes: "base" marks the remote gh acts on, and an older
	// gh wrote the repository's full name instead.
	Resolved string
}

// repoCommands are the gh commands whose target is one repository: the one
// --repo names, or the current directory's. Others, such as gh repo create
// or gh gist, act on something else.
var repoCommands = map[string]bool{"pr": true, "issue": true, "release": true, "label": true, "api": true}

// Repos returns the repositories the gh command in cmd acts on. ok is false
// when cmd isn't a gh command that acts on a repository, or when its target
// can't be told from the command and remotes, the remotes of the directory
// it runs in.
//
// A github.com URL among the arguments counts as a target as well, since
// gh pr and gh issue take one in place of a number; it can't be told from
// a URL in a flag's value, so it only ever adds a repository.
func Repos(cmd string, remotes func() ([]Remote, error)) (repos []Repo, ok bool) {
	args, env, ok := parse(cmd)
	if !ok || len(args) < 2 || args[0] != "gh" || !repoCommands[args[1]] {
		return nil, false
	}
	if host := env["GH_HOST"]; host != "" && host != "github.com" {
		return nil, false
	}
	t, ok := named(args[1:])
	if !ok {
		return nil, false
	}
	if repo, set := env["GH_REPO"]; set {
		r, ok := parseRepo(repo)
		if !ok {
			return nil, false
		}
		t.flagged = append(t.flagged, r)
	}
	repos = append(t.flagged, t.urls...)
	switch {
	case t.endpoint != nil:
		repos = append(repos, *t.endpoint)
	case len(t.flagged) == 0:
		list, err := remotes()
		if err != nil {
			return nil, false
		}
		repo, ok := defaultRepo(list)
		if !ok {
			return nil, false
		}
		repos = append(repos, repo)
	}
	return repos, true
}

// parse splits cmd into its words and leading assignments, or reports
// false when any of them depends on runtime state.
func parse(cmd string) (args []string, env map[string]string, ok bool) {
	file, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, nil, false
	}
	call, isCall := file.Stmts[0].Cmd.(*syntax.CallExpr)
	if !isCall {
		return nil, nil, false
	}
	env = map[string]string{}
	for _, assign := range call.Assigns {
		value := ""
		if assign.Value != nil {
			v, static := segment.StaticWord(assign.Value)
			if !static {
				return nil, nil, false
			}
			value = v
		}
		env[assign.Name.Value] = value
	}
	for _, word := range call.Args {
		arg, static := segment.StaticWord(word)
		if !static {
			return nil, nil, false
		}
		args = append(args, arg)
	}
	return args, env, true
}

// apiValueFlags are the gh api flags that take a value, so the endpoint is
// the first argument that is neither a flag nor one of their values.
var apiValueFlags = map[string]bool{
	"-X": true, "--method": true, "-H": true, "--header": true,
	"-f": true, "--raw-field": true, "-F": true, "--field": true,
	"--input": true, "-q": true, "--jq": true, "-t": true, "--template": true,
	"-p": true, "--preview": true, "--cache": true, "--hostname": true,
}

// targets are the repositories a gh command's arguments name.
type targets struct {
	flagged []Repo // From --repo or -R.
	urls    []Repo // From github.com URL arguments.
	// endpoint is the repository a gh api endpoint is under, nil when the
	// endpoint leaves it to gh's {owner} and {repo} placeholders.
	endpoint     *Repo
	endpointSeen bool
}

// named returns the repositories args, a gh command after "gh", name. ok
// is false when they name something this can't place, such as another host
// or a gh api endpoint that isn't under a repository.
func named(args []string) (t targets, ok bool) {
	api := args[0] == "api"
	rest := args[1:]
	for len(rest) > 0 {
		arg := rest[0]
		rest = rest[1:]
		flag, value, hasValue := strings.Cut(arg, "=")
		if !hasValue && takesValue(flag, api) {
			if len(rest) == 0 {
				return targets{}, false
			}
			value = rest[0]
			rest = rest[1:]
		}
		if !t.add(arg, flag, value, api) {
			return targets{}, false
		}
	}
	return t, true
}

func takesValue(flag string, api bool) bool {
	return flag == "--repo" || flag == "-R" || flag == "--hostname" || api && apiValueFlags[flag]
}

// add records what one argument, or a flag and its value, names.
func (t *targets) add(arg, flag, value string, api bool) bool {
	switch {
	case flag == "--repo" || flag == "-R":
		return t.addRepo(value)
	case flag == "--hostname":
		return value == "github.com"
	case strings.HasPrefix(arg, "-R") && !strings.HasPrefix(arg, "--"):
		return t.addRepo(arg[2:])
	case strings.HasPrefix(arg, "-"):
		return true
	case api && !t.endpointSeen:
		t.endpointSeen = true
		repo, placeholders, ok := apiRepo(arg)
		if ok && !placeholders {
			t.endpoint = &repo
		}
		return ok
	}
	repo, isURL := urlRepo(arg)
	if !isURL {
		return true
	}
	t.urls = append(t.urls, repo)
	return repo != (Repo{})
}

func (t *targets) addRepo(s string) bool {
	repo, ok := parseRepo(s)
	t.flagged = append(t.flagged, repo)
	return ok
}

// apiRepo returns the repository a gh api endpoint is under. placeholders
// means it is under the current repository through gh's {owner} and {repo}.
func apiRepo(endpoint string) (repo Repo, placeholders, ok bool) {
	endpoint = strings.TrimPrefix(endpoint, "https://api.github.com")
	parts := strings.Split(strings.TrimPrefix(endpoint, "/"), "/")
	if len(parts) < 3 || parts[0] != "repos" {
		return Repo{}, false, false
	}
	if parts[1] == "{owner}" && parts[2] == "{repo}" {
		return Repo{}, true, true
	}
	if parts[1] == "" || parts[2] == "" || strings.ContainsAny(parts[1]+parts[2], "{}") {
		return Repo{}, false, false
	}
	return Repo{Owner: parts[1], Name: parts[2]}, false, true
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
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return Repo{}, true
	}
	return Repo{Owner: parts[0], Name: strings.TrimSuffix(parts[1], ".git")}, true
}

// parseRepo reads gh's OWNER/REPO or HOST/OWNER/REPO.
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

// defaultRepo is the repository gh acts on in a directory with these
// remotes when the command names none: the one `gh repo set-default`
// chose, or the only GitHub remote. With several GitHub remotes and no
// choice recorded gh picks by remote name, so this gives up rather than
// guess.
func defaultRepo(remotes []Remote) (Repo, bool) {
	var github []Repo
	for _, remote := range remotes {
		repo, ok := remoteRepo(remote.URL)
		if !ok {
			continue
		}
		switch remote.Resolved {
		case "":
		case "base":
			return repo, true
		default:
			return parseRepo(remote.Resolved)
		}
		github = append(github, repo)
	}
	if len(github) != 1 {
		return Repo{}, false
	}
	return github[0], true
}

// remoteRepo reads the repository from a GitHub remote URL: https, ssh://
// or scp-like, on github.com or an ssh alias for it named github.com-*.
func remoteRepo(url string) (Repo, bool) {
	var host, path string
	switch {
	case strings.Contains(url, "://"):
		_, rest, _ := strings.Cut(url, "://")
		host, path, _ = strings.Cut(rest, "/")
		if _, h, found := strings.Cut(host, "@"); found {
			host = h
		}
		host, _, _ = strings.Cut(host, ":")
	default:
		var found bool
		host, path, found = strings.Cut(url, ":")
		if !found {
			return Repo{}, false
		}
		if _, h, found := strings.Cut(host, "@"); found {
			host = h
		}
	}
	if host != "github.com" && host != "ssh.github.com" && !strings.HasPrefix(host, "github.com-") {
		return Repo{}, false
	}
	return parseRepo(strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git"))
}
