package commands

import (
	"fmt"
	"regexp"
	"strings"
)

// FormatExpansionXML wraps expanded command content in a
// <command_expansion> XML block that records the command line the user
// invoked (e.g. "/review fix typo"). The full content is still sent to
// the LLM; the chat UI displays only the command line. A non-empty location
// (the command's COMMAND.md) is recorded so the agent can resolve files the
// command references relative to its own directory.
func FormatExpansionXML(commandLine, location, content string) string {
	attrs := fmt.Sprintf("command=\"%s\"", escapeAttr(commandLine))
	if location != "" {
		attrs += fmt.Sprintf(" location=\"%s\"", escapeAttr(location))
	}
	return fmt.Sprintf("<command_expansion %s>\n%s\n</command_expansion>", attrs, content)
}

func escapeAttr(value string) string {
	escaped := strings.ReplaceAll(value, "&", "&amp;")
	return strings.ReplaceAll(escaped, `"`, "&quot;")
}

// expansionRe matches <command_expansion command="...">...</command_expansion>
// blocks and captures the command line. Like the skill_content pattern it
// mirrors, the non-greedy body match closes at the first
// "\n</command_expansion>" — content containing that literal sequence
// collapses incorrectly. See TestCollapseExpansionXML_ContentContainsClosingTag.
var expansionRe = regexp.MustCompile(`(?s)<command_expansion command="([^"]*)"(?: location="[^"]*")?>\n.*?\n</command_expansion>`)

// CollapseExpansionXML replaces <command_expansion> XML blocks with the
// compact command line the user invoked (e.g. "/review fix typo"). Used
// for display in the chat thread and prompt history; the full expansion
// is still sent to the LLM.
func CollapseExpansionXML(text string) string {
	return expansionRe.ReplaceAllStringFunc(text, func(match string) string {
		return unescapeAttr(expansionRe.FindStringSubmatch(match)[1])
	})
}

var workflowTurnRe = regexp.MustCompile(`(?s)\A<workflow_turn command="([^"]*)">\n(.*)\n</workflow_turn>\z`)

// ParseWorkflowTurnXML reports whether text is a whole <workflow_turn>
// element and returns its command line (e.g. "/build") and prompt.
// Sessions made by older workflow runs hold prompts wrapped this way.
func ParseWorkflowTurnXML(text string) (command, prompt string, ok bool) {
	m := workflowTurnRe.FindStringSubmatch(text)
	if m == nil {
		return "", "", false
	}
	return unescapeAttr(m[1]), m[2], true
}

// CommandRequestClose ends a <command_request> element. Arguments holding
// it can't be sent in one, since its body isn't escaped.
const CommandRequestClose = "</command_request"

// FormatCommandRequestXML is what the chief window sends for a command it
// starts a lead on: the command's slash name, the names of the skill chips
// sent with it, and its raw arguments as the element's body, unescaped so
// the chief can copy them exactly. Callers refuse arguments holding
// [CommandRequestClose].
func FormatCommandRequestXML(name string, skillNames []string, rawArguments string) string {
	attrs := fmt.Sprintf("name=\"%s\"", escapeAttr(name))
	if len(skillNames) > 0 {
		attrs += fmt.Sprintf(" skills=\"%s\"", escapeAttr(strings.Join(skillNames, ",")))
	}
	return fmt.Sprintf("<command_request %s>%s</command_request>", attrs, rawArguments)
}

var commandRequestRe = regexp.MustCompile(`(?s)<command_request name="([^"]*)"(?: skills="([^"]*)")?>(.*?)</command_request>`)

// CollapseCommandRequestXML replaces <command_request> elements with the
// command line the user typed (e.g. "/build plans/x.md") and returns the
// skill names they carried, so the chat shows, and the composer restores,
// what the user typed with its chips.
func CollapseCommandRequestXML(text string) (string, []string) {
	var skillNames []string
	collapsed := commandRequestRe.ReplaceAllStringFunc(text, func(match string) string {
		m := commandRequestRe.FindStringSubmatch(match)
		if m[2] != "" {
			skillNames = append(skillNames, strings.Split(unescapeAttr(m[2]), ",")...)
		}
		line := "/" + unescapeAttr(m[1])
		if m[3] != "" {
			line += " " + m[3]
		}
		return line
	})
	return collapsed, skillNames
}

func unescapeAttr(value string) string {
	unescaped := strings.ReplaceAll(value, "&quot;", `"`)
	return strings.ReplaceAll(unescaped, "&amp;", "&")
}
