package agent

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	chiefKeptExchanges = 3
	chiefKeptTokens    = 30_000
)

//go:embed templates/chief_summary.md
var chiefSummaryPrompt string

// shortCacheTTL is how long Anthropic keeps a cache entry written without a
// TTL.
const shortCacheTTL = 5 * time.Minute

func cacheLifetime(ttl string) time.Duration {
	if ttl == hourCacheTTL {
		return time.Hour
	}
	return shortCacheTTL
}

type cacheWrite struct {
	at       time.Time
	model    string
	overhead int
}

func (a *sessionAgent) cacheWriteNow(model Model) cacheWrite {
	return cacheWrite{at: a.now(), overhead: a.RequestOverhead(), model: model.Model.Provider() + "/" + model.Model.Model()}
}

func (p cacheWrite) sameAs(other cacheWrite) bool {
	return p.model == other.model && p.overhead == other.overhead
}

const cacheWarmMargin = time.Minute

func (a *sessionAgent) chiefSummaryCall(call *sideCall, sess session.Session, history []fantasy.Message, model Model, allowWarm bool) (fantasy.Agent, fantasy.AgentStreamCall) {
	ttl := a.cacheTTL(model, sess.ParentSessionID)
	last, cached := a.lastCacheWrite.Get(sess.ID)
	now := a.cacheWriteNow(model)
	warm := allowWarm && cached && !anthropicCacheDisabled() && last.sameAs(now) && now.at.Before(last.at.Add(cacheLifetime(ttl)-cacheWarmMargin))
	call.model = model
	call.markers = false
	call.cacheTTL = ""
	var tools []fantasy.AgentTool
	var cacheOpts fantasy.ProviderOptions
	headers := sessionHeaders(sess.ID)
	if warm {
		cacheOpts = a.getCacheControlOptions()
		tools = withCachedLastTool(refusingTools(a.tools.Copy()), cacheOpts)
		call.markers = true
		call.cacheTTL = ttl
		call.model = pricedForCacheTTL(call.model, ttl)
		if ttl != "" {
			headers[hourCacheHeader] = ttl
		}
	}
	call.tools = tools
	agent := fantasy.NewAgent(call.model.Model,
		fantasy.WithSystemPrompt(withMCPInstructions(a.systemPrompt.Get(), a.mcpListing.Get())),
		fantasy.WithTools(tools...),
		fantasy.WithUserAgent(userAgent),
	)
	streamCall := call.streamCall(chiefSummaryPrompt + todaySection(sess.Todos))
	streamCall.Messages = history
	streamCall.Headers = headers
	streamCall.StopWhen = []fantasy.StopCondition{fantasy.StepCountIs(1)}
	streamCall.PrepareStep = func(ctx context.Context, options fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
		for i := range options.Messages {
			options.Messages[i].ProviderOptions = nil
		}
		options.Messages = a.workaroundProviderMediaLimitations(options.Messages, call.model)
		if warm {
			addCacheControl(options.Messages, cacheOpts)
		}
		return call.prepareStep(ctx, options)
	}
	return agent, streamCall
}

// refusingTools keeps the chief's tool definitions in a warm summary request
// because Anthropic caches tools as part of the prompt prefix: without them
// the request would match nothing its last turn cached.
func refusingTools(agentTools []fantasy.AgentTool) []fantasy.AgentTool {
	refusing := make([]fantasy.AgentTool, len(agentTools))
	for i, tool := range agentTools {
		refusing[i] = &refusingTool{AgentTool: tool}
	}
	return refusing
}

type refusingTool struct {
	fantasy.AgentTool
}

func (*refusingTool) Run(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.NewTextErrorResponse("Tools don't run while the conversation is being compacted; write the summary instead."), nil
}

// todaySection is the chief's todo list as its compaction sees it: the
// user's Today, which the harness appends to the summary itself.
func todaySection(todos []session.Todo) string {
	if len(todos) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\n## His Today list\n\n")
	for _, t := range todos {
		fmt.Fprintf(&sb, "- [%s] %s\n", t.Status, todayItem(t))
	}
	sb.WriteString("\nIt follows your summary word for word, so don't restate it.")
	return sb.String()
}

// todayAfterCompaction is the user's Today as the chief reads it after a
// compaction, so it can update the list rather than rebuild it.
func todayAfterCompaction(todos []session.Todo) string {
	if len(todos) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\n## His Today list (your todos)\n\n")
	for _, t := range todos {
		fmt.Fprintf(&sb, "- [%s] %s\n", t.Status, todayItem(t))
	}
	return strings.TrimRight(sb.String(), "\n")
}

// todayItem is a Today item's focus, with its next step while it's open.
func todayItem(t session.Todo) string {
	if t.ActiveForm == "" || t.Status == session.TodoStatusCompleted {
		return t.Content
	}
	return fmt.Sprintf("%s (next: %s)", t.Content, t.ActiveForm)
}
