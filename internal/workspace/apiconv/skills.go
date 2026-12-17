package apiconv

import (
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/skills"
)

var skillStateNames = map[skills.DiscoveryState]string{skills.StateNormal: "normal", skills.StateError: "error"}

func SkillStates(states []*skills.SkillState) []api.SkillState {
	out := make([]api.SkillState, 0, len(states))
	for _, s := range states {
		wire := api.SkillState{Name: s.Name, Path: s.Path, State: skillStateNames[s.State]}
		if s.Err != nil {
			wire.Error = s.Err.Error()
		}
		out = append(out, wire)
	}
	return out
}

// FromSkillStates converts wire skill states back. An unknown state reads
// as an error.
func FromSkillStates(states []api.SkillState) []*skills.SkillState {
	out := make([]*skills.SkillState, 0, len(states))
	for _, s := range states {
		state := &skills.SkillState{Name: s.Name, Path: s.Path, State: skills.StateError}
		if s.State == skillStateNames[skills.StateNormal] {
			state.State = skills.StateNormal
		}
		if s.Error != "" {
			state.Err = errors.New(s.Error)
		}
		out = append(out, state)
	}
	return out
}

// Skill converts a skill to its wire form, leaving out its metadata.
func Skill(s *skills.Skill) api.Skill {
	return api.Skill{
		Name: s.Name, Description: s.Description, License: s.License, Compatibility: s.Compatibility,
		Unlisted: s.Unlisted, Instructions: s.Instructions, Path: s.Path, SkillFilePath: s.SkillFilePath,
		Source: s.Source, DisplayName: s.DisplayName,
	}
}

func FromSkill(s api.Skill) *skills.Skill {
	return &skills.Skill{
		Name: s.Name, Description: s.Description, License: s.License, Compatibility: s.Compatibility,
		Unlisted: s.Unlisted, Instructions: s.Instructions, Path: s.Path, SkillFilePath: s.SkillFilePath,
		Source: s.Source, DisplayName: s.DisplayName,
	}
}

func Commands(custom []commands.CustomCommand, prompts []commands.MCPPrompt) []api.Command {
	out := make([]api.Command, 0, len(custom)+len(prompts))
	for _, c := range custom {
		out = append(out, api.Command{
			Kind: api.CommandCustom, ID: c.ID, Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint,
			Skills: c.Skills, Content: c.Content, Arguments: arguments(c.Arguments), Source: c.Source,
			DisplayName: c.DisplayName, Location: c.Location, Problems: c.Problems, UserOnly: c.UserOnly,
			ChiefFollow: c.ChiefFollow, Interactive: c.Interactive,
		})
	}
	for _, p := range prompts {
		out = append(out, api.Command{
			Kind: api.CommandMCPPrompt, ID: p.ID, Title: p.Title, Description: p.Description,
			Arguments: arguments(p.Arguments), PromptID: p.PromptID, ClientID: p.ClientID,
		})
	}
	return out
}

func arguments(in []commands.Argument) []api.CommandArgument {
	var out []api.CommandArgument
	for _, a := range in {
		out = append(out, api.CommandArgument{
			ID: a.ID, Title: a.Title, Description: a.Description, DefaultValue: a.DefaultValue, Required: a.Required,
		})
	}
	return out
}

// FromCommands splits wire commands back into custom commands and MCP
// prompts. A command of an unknown kind is dropped.
func FromCommands(in []api.Command) ([]commands.CustomCommand, []commands.MCPPrompt) {
	var custom []commands.CustomCommand
	var prompts []commands.MCPPrompt
	for _, c := range in {
		switch c.Kind {
		case api.CommandCustom:
			custom = append(custom, commands.CustomCommand{
				ID: c.ID, Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint,
				Skills: c.Skills, Content: c.Content, Arguments: fromArguments(c.Arguments), Source: c.Source,
				DisplayName: c.DisplayName, Location: c.Location, Problems: c.Problems, UserOnly: c.UserOnly,
				ChiefFollow: c.ChiefFollow, Interactive: c.Interactive,
			})
		case api.CommandMCPPrompt:
			prompts = append(prompts, commands.MCPPrompt{
				ID: c.ID, Title: c.Title, Description: c.Description,
				Arguments: fromArguments(c.Arguments), PromptID: c.PromptID, ClientID: c.ClientID,
			})
		}
	}
	return custom, prompts
}

func fromArguments(in []api.CommandArgument) []commands.Argument {
	var out []commands.Argument
	for _, a := range in {
		out = append(out, commands.Argument{
			ID: a.ID, Title: a.Title, Description: a.Description, DefaultValue: a.DefaultValue, Required: a.Required,
		})
	}
	return out
}
