package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import "github.com/Broderick-Westrope/anvil/internal/skills"

func (w *Workspace) SkillStates() []*skills.SkillState {
	w.missing("SkillStates")
	return nil
}

func (w *Workspace) ActiveSkillByName(_ string) *skills.Skill {
	w.missing("ActiveSkillByName")
	return nil
}
