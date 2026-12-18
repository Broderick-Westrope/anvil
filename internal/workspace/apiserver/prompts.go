package apiserver

import (
	"cmp"
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// audienceOfRoot returns the clients viewing a session in root's session
// tree, or every client when none does.
func (s *Server) audienceOfRoot(root string) api.Audience {
	var ids []string
	for sessionID, clients := range s.app.SessionViewers() {
		if cmp.Or(s.app.SessionRoot(s.ctx, sessionID), sessionID) == root {
			ids = append(ids, clients...)
		}
	}
	if len(ids) == 0 {
		return api.Audience{All: true}
	}
	slices.Sort(ids)
	return api.Audience{ClientIDs: slices.Compact(ids)}
}
