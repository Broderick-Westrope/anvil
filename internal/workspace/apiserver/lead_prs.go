package apiserver

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

var prURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/(\d+)`)

// reportedPRs are the GitHub pull requests the lead's own reports name,
// each once whatever its case, first named first, holding only their
// number and URL. A
// stored result also quotes the call's task, steers and follow-ups, which
// the lead didn't write.
func reportedPRs(results []string) []api.PullRequest {
	var out []api.PullRequest
	for _, result := range results {
		for _, m := range prURL.FindAllStringSubmatch(agent.ReportText(result), -1) {
			number, err := strconv.Atoi(m[1])
			if err != nil || slices.ContainsFunc(out, func(pr api.PullRequest) bool { return strings.EqualFold(pr.URL, m[0]) }) {
				continue
			}
			out = append(out, api.PullRequest{Number: number, URL: m[0]})
		}
	}
	return out
}

// prLookups caps the gh lookups of a lead.artifacts read.
const prLookups = 8

// pullRequests reads the prLookups last named of prs with gh run in dir,
// the last named first so a deadline leaves the oldest unread, keeping one
// gh didn't read as it is and each one's URL as named. The error joins why
// gh couldn't look a pull request up, leaving out one it found doesn't
// exist.
func (r changeReader) pullRequests(ctx context.Context, dir string, prs []api.PullRequest) ([]api.PullRequest, error) {
	out := append([]api.PullRequest{}, prs...)
	var errs []error
	for i := len(out) - 1; i >= max(len(out)-prLookups, 0); i-- {
		read, err := r.viewPR(ctx, dir, out[i].URL)
		switch {
		case err != nil && !noSuchPR(err):
			errs = append(errs, err)
		case err == nil && read != nil:
			read.URL = out[i].URL
			out[i] = *read
		}
	}
	return out, errors.Join(errs...)
}

// noSuchPR reports whether gh's err says the pull request or its repo
// doesn't exist, rather than that gh couldn't look.
func noSuchPR(err error) bool {
	return noPullRequest(err) || strings.Contains(strings.ToLower(err.Error()), "could not resolve to a")
}
