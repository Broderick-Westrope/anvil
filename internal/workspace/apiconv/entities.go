package apiconv

import (
	"encoding/json"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func PendingSteers(steers []agent.PendingSteer) []api.PendingSteer {
	out := make([]api.PendingSteer, 0, len(steers))
	for _, s := range steers {
		out = append(out, api.PendingSteer{ID: s.ID, Text: s.Text, From: string(s.From), Interrupt: s.Interrupt, QuestionID: s.QuestionID})
	}
	return out
}

func FromPendingSteers(steers []api.PendingSteer) []agent.PendingSteer {
	out := make([]agent.PendingSteer, 0, len(steers))
	for _, s := range steers {
		out = append(out, agent.PendingSteer{ID: s.ID, Text: s.Text, From: agent.SteerSource(s.From), Interrupt: s.Interrupt, QuestionID: s.QuestionID})
	}
	return out
}

func BackgroundTasks(tasks []agent.BackgroundTask) []api.BackgroundTask {
	out := make([]api.BackgroundTask, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, api.BackgroundTask{
			CallID: t.CallID, ChildSessionID: t.ChildSessionID, ParentSessionID: t.ParentSessionID,
			Handle: t.Handle, Description: t.Description, AgentType: t.AgentType, StartedAt: t.StartedAt,
		})
	}
	return out
}

func FromBackgroundTask(t api.BackgroundTask) agent.BackgroundTask {
	return agent.BackgroundTask{
		CallID: t.CallID, ChildSessionID: t.ChildSessionID, ParentSessionID: t.ParentSessionID,
		Handle: t.Handle, Description: t.Description, AgentType: t.AgentType, StartedAt: t.StartedAt,
	}
}

func SteersReturned(items []agent.SubagentSteersReturned) []api.SteersReturned {
	out := make([]api.SteersReturned, 0, len(items))
	for _, r := range items {
		out = append(out, api.SteersReturned{ID: r.ID, RootSessionID: r.RootSessionID, SessionID: r.SessionID, Steers: r.Steers, Reason: r.Reason, Client: r.Client})
	}
	return out
}

func FromSteersReturned(items []api.SteersReturned) []agent.SubagentSteersReturned {
	out := make([]agent.SubagentSteersReturned, 0, len(items))
	for _, r := range items {
		out = append(out, agent.SubagentSteersReturned{ID: r.ID, RootSessionID: r.RootSessionID, SessionID: r.SessionID, Steers: r.Steers, Reason: r.Reason, Client: r.Client})
	}
	return out
}

func Jobs(jobs []shell.JobInfo) []api.Job {
	out := make([]api.Job, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, api.Job{
			ID: j.ID, SessionID: j.SessionID, Origin: string(j.Origin), Command: j.Command, Description: j.Description,
			WorkingDir: j.WorkingDir, StartedAt: j.StartedAt, CompletedAt: j.CompletedAt, LastOutputAt: j.LastOutputAt,
			Done: j.Done, ExitCode: j.ExitCode, EndReason: j.EndReason,
		})
	}
	return out
}

func FromJob(j api.Job) shell.JobInfo {
	return shell.JobInfo{
		ID: j.ID, SessionID: j.SessionID, Origin: shell.JobOrigin(j.Origin), Command: j.Command, Description: j.Description,
		WorkingDir: j.WorkingDir, StartedAt: j.StartedAt, CompletedAt: j.CompletedAt, LastOutputAt: j.LastOutputAt,
		Done: j.Done, ExitCode: j.ExitCode, EndReason: j.EndReason,
	}
}

var lspStateNames = map[lsp.ServerState]string{
	lsp.StateUnstarted: "unstarted",
	lsp.StateStarting:  "starting",
	lsp.StateReady:     "ready",
	lsp.StateError:     "error",
	lsp.StateStopped:   "stopped",
	lsp.StateDisabled:  "disabled",
}

func LSPStateName(s lsp.ServerState) string {
	if name, ok := lspStateNames[s]; ok {
		return name
	}
	return "unknown"
}

func FromLSPStateName(name string) lsp.ServerState {
	for s, n := range lspStateNames {
		if n == name {
			return s
		}
	}
	return lsp.StateUnstarted
}

// AgentModel converts the large model, or nil when it can't be encoded.
func AgentModel(m workspace.AgentModel) *api.AgentModel {
	m.ModelCfg.ProviderOptions = nil
	m.CatwalkCfg.Options.ProviderOptions = nil
	selected, err := json.Marshal(m.ModelCfg)
	if err != nil {
		return nil
	}
	catwalk, err := json.Marshal(m.CatwalkCfg)
	if err != nil {
		return nil
	}
	return &api.AgentModel{Selected: selected, Catwalk: catwalk}
}

func FromAgentModel(m *api.AgentModel) workspace.AgentModel {
	var out workspace.AgentModel
	if m == nil {
		return out
	}
	_ = json.Unmarshal(m.Selected, &out.ModelCfg)
	_ = json.Unmarshal(m.Catwalk, &out.CatwalkCfg)
	return out
}
