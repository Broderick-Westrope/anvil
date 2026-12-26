package apiserver

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

var (
	linkLike = regexp.MustCompile(`https://\S+`)
	prPath   = regexp.MustCompile(`^/[\w.-]+/[\w.-]+/pull/(\d+)`)
)

// prLinks are the GitHub pull request URLs in text, each cut after its
// number.
func prLinks(text string) []api.PullRequest {
	var out []api.PullRequest
	for _, link := range linkLike.FindAllString(text, -1) {
		u, err := url.Parse(link)
		if err != nil || u.Host != "github.com" {
			continue
		}
		m := prPath.FindStringSubmatch(u.EscapedPath())
		if m == nil {
			continue
		}
		number, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		out = append(out, api.PullRequest{Number: number, URL: "https://github.com" + m[0]})
	}
	return out
}

// reportedPRs are every mention of a GitHub pull request in the lead's own
// reports, in the order named, holding only its number and URL. A stored
// result also quotes the call's task, steers and follow-ups, which the
// lead didn't write.
func reportedPRs(results []string) []api.PullRequest {
	var out []api.PullRequest
	for _, result := range results {
		out = append(out, prLinks(agent.ReportText(result))...)
	}
	return out
}

// distinctPRs lists each pull request mentions name once whatever its
// case, first named first with its URL as first named.
func distinctPRs(mentions []api.PullRequest) []api.PullRequest {
	out := []api.PullRequest{}
	seen := map[string]struct{}{}
	for _, m := range mentions {
		key := strings.ToLower(m.URL)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, m)
		}
	}
	return out
}

// prLookups caps the gh lookups of a lead.artifacts read.
const prLookups = 8

// pullRequests lists mentions' distinctPRs, reading the prLookups most
// recently mentioned with gh run in dir, most recent first, so a deadline
// leaves the oldest unread. It stops once ctx ends and keeps a pull request
// gh didn't read as mentioned. The error joins why gh couldn't look one up,
// leaving out one gh found doesn't exist.
func (r changeReader) pullRequests(ctx context.Context, dir string, mentions []api.PullRequest) ([]api.PullRequest, error) {
	out := distinctPRs(mentions)
	at := map[string]int{}
	for j, pr := range out {
		at[strings.ToLower(pr.URL)] = j
	}
	looked := map[int]struct{}{}
	var errs []error
	for i := len(mentions) - 1; i >= 0 && len(looked) < prLookups && ctx.Err() == nil; i-- {
		j := at[strings.ToLower(mentions[i].URL)]
		if _, ok := looked[j]; ok {
			continue
		}
		looked[j] = struct{}{}
		read, err := r.viewPR(ctx, dir, out[j].URL)
		switch {
		case err != nil && !noSuchPR(err):
			errs = append(errs, err)
		case err == nil && read != nil:
			read.URL = out[j].URL
			out[j] = *read
		}
	}
	return out, errors.Join(errs...)
}

// noSuchPR reports whether gh's err says the pull request or its repo
// doesn't exist, rather than that gh couldn't look.
func noSuchPR(err error) bool {
	return noPullRequest(err) || strings.Contains(strings.ToLower(err.Error()), "could not resolve to a")
}
