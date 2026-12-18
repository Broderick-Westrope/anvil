package permission

import (
	"cmp"
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/config"
)

type SessionGrants struct {
	SessionID   string
	AutoApprove bool
	Rules       []config.PermissionRule
}

func (s *permissionService) ExportSessionGrants() []SessionGrants {
	bySession := map[string]*SessionGrants{}
	get := func(id string) *SessionGrants {
		if bySession[id] == nil {
			bySession[id] = &SessionGrants{SessionID: id}
		}
		return bySession[id]
	}
	s.autoApproveSessionsMu.RLock()
	for id, on := range s.autoApproveSessions {
		if on {
			get(id).AutoApprove = true
		}
	}
	s.autoApproveSessionsMu.RUnlock()
	s.sessionRulesMu.RLock()
	for id, rules := range s.sessionRules {
		if len(rules) > 0 {
			get(id).Rules = cloneRules(rules)
		}
	}
	s.sessionRulesMu.RUnlock()
	grants := make([]SessionGrants, 0, len(bySession))
	for _, g := range bySession {
		grants = append(grants, *g)
	}
	slices.SortFunc(grants, func(a, b SessionGrants) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return grants
}

func (s *permissionService) ImportSessionGrants(grants []SessionGrants) {
	s.autoApproveSessionsMu.Lock()
	for _, g := range grants {
		if g.AutoApprove {
			s.autoApproveSessions[g.SessionID] = true
		}
	}
	s.autoApproveSessionsMu.Unlock()
	s.sessionRulesMu.Lock()
	for _, g := range grants {
		if len(g.Rules) > 0 {
			s.sessionRules[g.SessionID] = cloneRules(g.Rules)
		}
	}
	s.sessionRulesMu.Unlock()
}
