package agent

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/tidwall/sjson"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
)

// deferredCallText answers a deferred call within the step. onToolResult
// never stores it and the turn stops after the step, so no provider sees
// it.
const deferredCallText = "Deferred for an Anvil restart"

// maxParallelDeferred is how many parallel tools a resume runs at once,
// as fantasy runs a step's.
const maxParallelDeferred = 5

// hookedDeferral is a call hookedTool's inner tool deferred after the
// hooks ran: the input they produced and what they add to the result.
type hookedDeferral struct {
	err      error
	toolName string
	input    string
	context  string
	metadata string
}

func (d *hookedDeferral) Error() string { return d.err.Error() }

func (d *hookedDeferral) Unwrap() error { return d.err }

// stoppedCall is a foreground task call whose child a restart stopped:
// the parent's task call defers, and other callers answer with resp.
type stoppedCall struct {
	resp fantasy.ToolResponse
}

func (s *stoppedCall) Error() string { return ErrRestarting.Error() }

func (s *stoppedCall) Unwrap() error { return ErrRestarting }

// isDeferral reports whether a tool's err defers its call: a prompt a
// restart withdrew, or a child a restart stopped.
func isDeferral(err error) bool {
	return errors.Is(err, permission.ErrDeferred) || errors.Is(err, ErrRestarting)
}

// deferredRunKey marks the context of a deferred call a resume runs.
type deferredRunKey struct{}

// resumingDeferred reports whether ctx runs a deferred call after a
// restart.
func resumingDeferred(ctx context.Context) bool {
	return ctx.Value(deferredRunKey{}) != nil
}

// deferringTool is one turn's view of a tool whose calls a restart can
// defer. It wraps hookedTool, so a task call made during the drain defers
// before its hooks run, and they run once, at the resume.
type deferringTool struct {
	fantasy.AgentTool
	turn *turn
}

func (t *turn) deferring(agentTools []fantasy.AgentTool) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, len(agentTools))
	for i, tool := range agentTools {
		out[i] = &deferringTool{AgentTool: tool, turn: t}
	}
	return out
}

func (d *deferringTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	if call.Name == TaskToolName && d.turn.a.admission.draining.Load() {
		return d.turn.deferCall(restart.DeferredCall{ToolCallID: call.ID, ToolName: call.Name, Input: call.Input}), nil
	}
	resp, err := d.AgentTool.Run(ctx, call)
	if !isDeferral(err) {
		return resp, err
	}
	var stopped *stoppedCall
	if errors.As(err, &stopped) && call.Name != TaskToolName {
		return stopped.resp, nil
	}
	deferred := restart.DeferredCall{ToolCallID: call.ID, ToolName: call.Name, Input: call.Input, HooksRan: true}
	var hooked *hookedDeferral
	switch {
	case errors.As(err, &hooked) && hooked.toolName == call.Name:
		deferred.Input, deferred.HookContext, deferred.HookMetadata = hooked.input, hooked.context, hooked.metadata
	case hooked != nil:
		// A tool that runs another, hooked, tool (call_mcp_tool) reruns
		// whole, since its own input isn't the inner tool's.
		deferred.HooksRan = false
	}
	return d.turn.deferCall(deferred), nil
}

// deferCall records call as deferred in the current step and returns the
// response that stands in for its result.
func (t *turn) deferCall(call restart.DeferredCall) fantasy.ToolResponse {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.deferred == nil {
		t.deferred = map[string]restart.DeferredCall{}
	}
	t.deferred[call.ToolCallID] = call
	return fantasy.NewTextResponse(deferredCallText)
}

func (t *turn) hasDeferred() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.deferred) > 0
}

func (t *turn) isDeferred(toolCallID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.deferred[toolCallID]
	return ok
}

// deferredCalls returns the calls the restart deferred, in call order.
func (t *turn) deferredCalls() []restart.DeferredCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.deferred) == 0 {
		return nil
	}
	var calls []restart.DeferredCall
	for _, tc := range t.assistant.ToolCalls() {
		if call, ok := t.deferred[tc.ID]; ok {
			calls = append(calls, call)
		}
	}
	return calls
}

// runDeferred runs the calls m deferred and writes their results under
// their original tool call IDs, chained from the leaf m holds, moves t's
// leaf past them and returns them. It reports whether the turn goes on:
// not when the leaf has moved since, which leaves the calls to the history
// builder's interrupted result, nor when a sibling or a re-asked prompt
// ended the turn.
func (t *turn) runDeferred(ctx context.Context, m restart.Marker) ([]message.Message, bool, error) {
	if t.leaf != m.LeafMessageID {
		return nil, false, nil
	}
	stopped := t.siblingStoppedTurn(ctx, m)
	results := t.a.runDeferredCalls(t.deferredContext(ctx, m), m.DeferredCalls)
	leaf := m.LeafMessageID
	var written []message.Message
	for _, result := range results {
		toolResult := t.a.convertToToolResult(result)
		toolResult.FinishedAt = time.Now().UnixMilli()
		msg, err := t.a.messages.CreateAtLeaf(context.WithoutCancel(ctx), t.call.SessionID, leaf, message.CreateMessageParams{
			Role:  message.Tool,
			Parts: []message.ContentPart{toolResult},
		})
		if errors.Is(err, message.ErrLeafMoved) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("write the result of deferred call %s: %w", result.ToolCallID, err)
		}
		written = append(written, msg)
		leaf = msg.ID
		stopped = stopped || result.StopTurn
	}
	t.leaf = leaf
	return written, !stopped, nil
}

// siblingStoppedTurn reports whether a call in the step m stopped after
// ended the turn, such as a denial: the step was then finished as the end
// of the turn.
func (t *turn) siblingStoppedTurn(ctx context.Context, m restart.Marker) bool {
	if m.AssistantMessageID == "" {
		return false
	}
	assistant, err := t.a.messages.Get(ctx, m.AssistantMessageID)
	return err == nil && assistant.FinishReason() == message.FinishReasonEndTurn
}

// deferredContext is the context m's deferred calls run with: what
// prepareStep gives a step's tools.
func (t *turn) deferredContext(ctx context.Context, m restart.Marker) context.Context {
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, t.call.SessionID)
	ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, cmp.Or(tools.GetRootSessionFromContext(ctx), t.call.SessionID))
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, m.AssistantMessageID)
	ctx = context.WithValue(ctx, tools.SupportsImagesContextKey, t.largeModel.CatwalkCfg.SupportsImages)
	ctx = context.WithValue(ctx, tools.ModelNameContextKey, t.largeModel.CatwalkCfg.Name)
	ctx = context.WithValue(ctx, ownerKey{}, struct{}{})
	return context.WithValue(ctx, deferredRunKey{}, struct{}{})
}

// runDeferredCalls runs calls as fantasy runs a step's: parallel tools at
// once, up to maxParallelDeferred, the others in order. It returns their
// results in call order.
func (a *sessionAgent) runDeferredCalls(ctx context.Context, calls []restart.DeferredCall) []fantasy.ToolResultContent {
	byName := map[string]fantasy.AgentTool{}
	for _, tool := range a.tools.Copy() {
		byName[tool.Info().Name] = tool
	}
	results := make([]fantasy.ToolResultContent, len(calls))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxParallelDeferred)
	for i, call := range calls {
		tool := byName[call.ToolName]
		if tool == nil || !tool.Info().Parallel {
			results[i] = runDeferredCall(ctx, tool, call)
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			results[i] = runDeferredCall(ctx, tool, call)
		})
	}
	wg.Wait()
	return results
}

// runDeferredCall runs call on tool: whole when its hooks haven't run,
// otherwise below them, on the input they produced, adding what they add
// to the result.
func runDeferredCall(ctx context.Context, tool fantasy.AgentTool, call restart.DeferredCall) fantasy.ToolResultContent {
	result := fantasy.ToolResultContent{ToolCallID: call.ToolCallID, ToolName: call.ToolName}
	if tool == nil {
		result.Result = fantasy.ToolResultOutputContentError{Error: errors.New("tool not found: " + call.ToolName)}
		return result
	}
	if hooked, ok := tool.(*hookedTool); ok && call.HooksRan {
		tool = hooked.inner
	}
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: call.ToolCallID, Name: call.ToolName, Input: call.Input})
	if call.HooksRan && err == nil {
		resp = withHookAdditions(resp, call)
	}
	result.ClientMetadata = resp.Metadata
	result.StopTurn = resp.StopTurn
	switch {
	case err != nil:
		result.Result = fantasy.ToolResultOutputContentError{Error: err}
	case resp.IsError:
		result.Result = fantasy.ToolResultOutputContentError{Error: errors.New(resp.Content)}
	case resp.Type == "image", resp.Type == "media":
		result.Result = fantasy.ToolResultOutputContentMedia{
			Data: base64.StdEncoding.EncodeToString(resp.Data), MediaType: resp.MediaType, Text: resp.Content,
		}
	default:
		result.Result = fantasy.ToolResultOutputContentText{Text: resp.Content}
	}
	return result
}

// withHookAdditions adds to resp what the hooks of call add, as
// hookedTool's finishResponse does.
func withHookAdditions(resp fantasy.ToolResponse, call restart.DeferredCall) fantasy.ToolResponse {
	if call.HookContext != "" {
		if resp.Content != "" {
			resp.Content += "\n"
		}
		resp.Content += call.HookContext
	}
	if call.HookMetadata != "" {
		meta := cmp.Or(resp.Metadata, "{}")
		if merged, err := sjson.SetRaw(meta, "hook", call.HookMetadata); err == nil {
			resp.Metadata = merged
		}
	}
	return resp
}
