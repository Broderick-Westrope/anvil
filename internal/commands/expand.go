package commands

import (
	"fmt"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/skills"
)

// Expansion is a custom command expanded for the model.
type Expansion struct {
	// Skills are the <skill_content> blocks of the command's preloaded
	// skills that resolved, or "" when none did.
	Skills string
	// Content is the command's body with its arguments substituted.
	Content string
	// XML is Content wrapped in a <command_expansion> element recording
	// the command line and the command's location.
	XML string
}

// Message is the expansion as sent to the model: the skills, then the XML.
func (e Expansion) Message() string {
	if e.Skills == "" {
		return e.XML
	}
	return e.Skills + "\n\n" + e.XML
}

// Expand substitutes rawArguments and namedArgs into cmd and resolves its
// preloaded skills with skillLookup. The TUI and the chief's task tool both
// expand through it, so a command reads the same to the model either way.
func Expand(cmd CustomCommand, rawArguments string, namedArgs map[string]string, skillLookup func(string) *skills.Skill) Expansion {
	content := SubstituteArgs(cmd.Content, namedArgs, rawArguments)
	return Expansion{
		Skills:  skills.ResolveContent(cmd.Skills, skillLookup),
		Content: content,
		XML:     FormatExpansionXML(commandLine(cmd, rawArguments, namedArgs), cmd.Location, content),
	}
}

// commandLine reconstructs the line that invoked cmd, e.g. "/review fix
// typo" or `/review scope="auth"`, as the compact display form of its
// expansion.
func commandLine(cmd CustomCommand, rawArguments string, namedArgs map[string]string) string {
	line := "/" + cmd.SlashName()
	if raw := strings.TrimSpace(rawArguments); raw != "" {
		line += " " + raw
	}
	for _, arg := range cmd.Arguments {
		if v := strings.TrimSpace(namedArgs[arg.ID]); v != "" {
			line += fmt.Sprintf(" %s=%q", arg.ID, v)
		}
	}
	return line
}
