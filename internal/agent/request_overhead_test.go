package agent

import (
	"context"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// infoTool is a tool that only describes itself.
type infoTool struct{ info fantasy.ToolInfo }

func (t *infoTool) Info() fantasy.ToolInfo { return t.info }
func (*infoTool) Run(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.ToolResponse{}, nil
}
func (*infoTool) ProviderOptions() fantasy.ProviderOptions   { return nil }
func (*infoTool) SetProviderOptions(fantasy.ProviderOptions) {}

func overheadTool(name string) *infoTool {
	return &infoTool{info: fantasy.ToolInfo{
		Name:        name,
		Description: "Submit your result.",
		Parameters:  map[string]any{"summary": map[string]any{"type": "string", "description": strings.Repeat("d", 500)}},
	}}
}

func TestRequestOverhead(t *testing.T) {
	t.Parallel()

	prompt := strings.Repeat("s", 1_000)
	bare := NewSessionAgent(SessionAgentOptions{SystemPrompt: prompt}).RequestOverhead()
	require.GreaterOrEqual(t, bare, 1_000, "counts the system prompt")

	withTool := NewSessionAgent(SessionAgentOptions{SystemPrompt: prompt, Tools: []fantasy.AgentTool{overheadTool("view")}}).RequestOverhead()
	require.Greater(t, withTool-bare, 500, "counts each visible tool's schema")
}

func TestRequestOverhead_CountsAnUnencodableToolByNameAndDescription(t *testing.T) {
	t.Parallel()

	prompt := strings.Repeat("s", 1_000)
	good := overheadTool("view")
	bare := NewSessionAgent(SessionAgentOptions{SystemPrompt: prompt}).RequestOverhead()
	goodSize := NewSessionAgent(SessionAgentOptions{SystemPrompt: prompt, Tools: []fantasy.AgentTool{good}}).RequestOverhead() - bare
	bad := overheadTool("bad")
	bad.info.Name = strings.Repeat("n", 10)
	bad.info.Description = strings.Repeat("d", 100)
	bad.info.Parameters = map[string]any{"unencodable": make(chan int)}

	got := NewSessionAgent(SessionAgentOptions{SystemPrompt: prompt, Tools: []fantasy.AgentTool{bad, good}}).RequestOverhead()

	require.Equal(t, bare+110+goodSize, got, "the unencodable tool counts 110 and later tools still count")
}
