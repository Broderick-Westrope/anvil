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

const deferredCallText = "Deferred for an Anvil restart"

const maxParallelDeferred = 5

type hookedDeferral struct {
	err      error
	toolName string
	input    string
	context  string
	metadata string
}

func (d *hookedDeferral) Error() string { return d.err.Error() }

func (d *hookedDeferral) Unwrap() error { return d.err }

type stoppedCall struct {
	resp fantasy.ToolResponse
}

func (s *stoppedCall) Error() string { return ErrRestarting.Error() }

func (s *stoppedCall) Unwrap() error { return ErrRestarting }

func isDeferral(err error) bool {
	return errors.Is(err, permission.ErrDeferred) || errors.Is(err, ErrRestarting)
}

type deferredRunKey struct{}

func resumingDeferred(ctx context.Context) bool {
	return ctx.Value(deferredRunKey{}) != nil
}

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
	return d.turn.deferCall(hookedDeferredCall(restart.DeferredCall{ToolCallID: call.ID, ToolName: call.Name, Input: call.Input}, err)), nil
}

func hookedDeferredCall(call restart.DeferredCall, err error) restart.DeferredCall {
	call.HooksRan = true
	var hooked *hookedDeferral
	switch {
	case errors.As(err, &hooked) && hooked.toolName == call.ToolName:
		call.Input, call.HookContext, call.HookMetadata = hooked.input, hooked.context, hooked.metadata
	case hooked != nil:
		call.HooksRan = false
	}
	return call
}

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

func (t *turn) runDeferred(ctx context.Context, m restart.Marker) ([]message.Message, bool, error) {
	if t.leaf != m.LeafMessageID {
		return nil, false, nil
	}
	stopped := t.siblingStoppedTurn(ctx, m)
	results, again := t.a.runDeferredCalls(t.deferredContext(ctx, m), m.DeferredCalls)
	leaf := m.LeafMessageID
	var written []message.Message
	for i, result := range results {
		if again[i] != nil {
			continue
		}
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
		t.a.trackJob(context.WithoutCancel(ctx), t.call.SessionID, m.AssistantMessageID, toolResult, msg.ID)
		written = append(written, msg)
		leaf = msg.ID
		stopped = stopped || result.StopTurn
	}
	t.leaf = leaf
	var still []restart.DeferredCall
	for _, call := range again {
		if call != nil {
			still = append(still, *call)
		}
	}
	if len(still) > 0 {
		return nil, false, t.a.deferAgain(ctx, m, leaf, still)
	}
	return written, !stopped, nil
}

func (a *sessionAgent) deferAgain(ctx context.Context, m restart.Marker, leaf string, calls []restart.DeferredCall) error {
	if a.restarts == nil {
		return ErrRestarting
	}
	next := m
	next.Owner, next.LeafMessageID, next.DeferredCalls = a.restarts.self, leaf, calls
	if err := a.restarts.store.SaveMarker(context.WithoutCancel(ctx), next); err != nil {
		return fmt.Errorf("keep the calls a restart deferred again, so they won't resume: %w", err)
	}
	a.restarts.spend(ctx, m)
	stop := &deferringStop{}
	for _, call := range calls {
		stop.toolCallIDs = append(stop.toolCallIDs, call.ToolCallID)
	}
	return stop
}

func (t *turn) siblingStoppedTurn(ctx context.Context, m restart.Marker) bool {
	if m.AssistantMessageID == "" {
		return false
	}
	assistant, err := t.a.messages.Get(ctx, m.AssistantMessageID)
	return err == nil && assistant.FinishReason() == message.FinishReasonEndTurn
}

func (t *turn) deferredContext(ctx context.Context, m restart.Marker) context.Context {
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, t.call.SessionID)
	ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, cmp.Or(tools.GetRootSessionFromContext(ctx), t.call.SessionID))
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, m.AssistantMessageID)
	ctx = context.WithValue(ctx, tools.SupportsImagesContextKey, t.largeModel.CatwalkCfg.SupportsImages)
	ctx = context.WithValue(ctx, tools.ModelNameContextKey, t.largeModel.CatwalkCfg.Name)
	ctx = context.WithValue(ctx, ownerKey{}, struct{}{})
	return context.WithValue(ctx, deferredRunKey{}, struct{}{})
}

func (a *sessionAgent) runDeferredCalls(ctx context.Context, calls []restart.DeferredCall) (results []fantasy.ToolResultContent, again []*restart.DeferredCall) {
	byName := map[string]fantasy.AgentTool{}
	for _, tool := range a.tools.Copy() {
		byName[tool.Info().Name] = tool
	}
	results = make([]fantasy.ToolResultContent, len(calls))
	again = make([]*restart.DeferredCall, len(calls))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxParallelDeferred)
	for i, call := range calls {
		tool := byName[call.ToolName]
		if tool == nil || !tool.Info().Parallel {
			results[i], again[i] = runDeferredCall(ctx, tool, call)
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			results[i], again[i] = runDeferredCall(ctx, tool, call)
		})
	}
	wg.Wait()
	return results, again
}

func runDeferredCall(ctx context.Context, tool fantasy.AgentTool, call restart.DeferredCall) (fantasy.ToolResultContent, *restart.DeferredCall) {
	result := fantasy.ToolResultContent{ToolCallID: call.ToolCallID, ToolName: call.ToolName}
	if tool == nil {
		result.Result = fantasy.ToolResultOutputContentError{Error: errors.New("tool not found: " + call.ToolName)}
		return result, nil
	}
	if hooked, ok := tool.(*hookedTool); ok && call.HooksRan {
		tool = hooked.inner
	}
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: call.ToolCallID, Name: call.ToolName, Input: call.Input})
	if isDeferral(err) {
		if !call.HooksRan {
			call = hookedDeferredCall(call, err)
		}
		return result, &call
	}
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
	return result, nil
}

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
