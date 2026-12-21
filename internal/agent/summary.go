package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// summaryRun holds the state of one summarize run: the compaction
// placeholder the summary streams into, and the contexts it writes with.
// Like turn's, its methods are the stream callbacks and the failure
// cleanup.
type summaryRun struct {
	a         *sessionAgent
	sessionID string
	// genCtx is the request context. persistCtx survives its cancellation,
	// so the cleanup after a canceled summary still lands.
	genCtx     context.Context
	persistCtx context.Context
	msg        *message.Message
}

func (s *summaryRun) onReasoningDelta(_, text string) error {
	s.msg.AppendReasoningContent(text)
	return s.a.messages.Update(s.genCtx, *s.msg)
}

func (s *summaryRun) onReasoningEnd(_ string, reasoning fantasy.ReasoningContent) error {
	// Handle anthropic signature.
	if anthropicData, ok := reasoning.ProviderMetadata["anthropic"]; ok {
		if signature, ok := anthropicData.(*anthropic.ReasoningOptionMetadata); ok && signature.Signature != "" {
			s.msg.AppendReasoningSignature(signature.Signature)
		}
	}
	s.msg.FinishThinking()
	return s.a.messages.Update(s.genCtx, *s.msg)
}

func (s *summaryRun) onTextDelta(_, text string) error {
	s.msg.AppendContent(text)
	return s.a.messages.Update(s.genCtx, *s.msg)
}

var errEmptySummary = errors.New("the summary came back without text")

const summaryFailedTitle = "Summary failed, so nothing was compacted"

// summaryTooLargeHint is what helps when the summary request itself is over
// the model's window: running it again sends the same history.
const summaryTooLargeHint = "The conversation is too long for this model to summarize. Switch to a model with a larger context window, or rewind to an earlier message (both in the TUI)"

// recordFailure ends a summary that failed with err. A summary nobody
// asked for (work that yields, like the chief's idle compaction), a
// canceled or unauthorized request, or one that came back without text
// drops the placeholder and moves the leaf back to its parent, as if no
// summary was asked for. Any other error is shown on the placeholder, which
// isn't a compaction boundary without its CompactionContent, so the context
// stays as it was and Summarize can be run again. It returns err, or the
// error that stopped the cleanup.
func (s *summaryRun) recordFailure(err error) error {
	var providerErr *fantasy.ProviderError
	owner, _ := s.genCtx.Value(ownerKey{}).(*submissionOwner)
	unasked := owner != nil && owner.yields
	if unasked || errors.Is(err, context.Canceled) || errors.Is(err, errEmptySummary) || s.genCtx.Err() != nil ||
		(errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnauthorized) {
		if moveErr := s.a.sessions.MoveLeaf(s.persistCtx, s.sessionID, s.msg.ParentMessageID); moveErr != nil {
			return fmt.Errorf("restoring summary parent: %w", moveErr)
		}
		if deleteErr := s.a.messages.Delete(s.persistCtx, s.msg.ID); deleteErr != nil {
			return fmt.Errorf("deleting summary placeholder: %w", deleteErr)
		}
		return err
	}
	failure := fmt.Errorf("%s: %w", summaryFailedTitle, err)
	details := err.Error()
	if errors.As(err, &providerErr) && providerErr.IsContextTooLarge() {
		failure = fmt.Errorf("%s. %s: %w", summaryFailedTitle, summaryTooLargeHint, err)
		details = summaryTooLargeHint + ".\n\n" + details
	}
	s.msg.AddFinish(message.FinishReasonError, summaryFailedTitle, details)
	if updateErr := s.a.messages.Update(s.persistCtx, *s.msg); updateErr != nil {
		return updateErr
	}
	return failure
}

type compactionCut struct {
	firstKeptEntryID string
	tokensBefore     int
	keptTokens       int
}

func (a *sessionAgent) cutForCompaction(sess session.Session, msgs, rawPath []message.Message) compactionCut {
	cut := compactionCut{firstKeptEntryID: message.ComputeFirstKeptEntryID(rawPath, 20000)}
	if a.chiefSummary {
		stored := slices.DeleteFunc(slices.Clone(msgs), func(m message.Message) bool { return m.ID == "" })
		cut.firstKeptEntryID = message.KeepLastExchanges(stored, chiefKeptExchanges, chiefKeptTokens)
	}
	overhead := (a.RequestOverhead() + 3) / 4
	cut.tokensBefore = int(sess.PromptTokens)
	if cut.tokensBefore == 0 {
		cut.tokensBefore = overhead + estimateTokens(msgs)
	}
	cut.keptTokens = overhead
	if kept := slices.IndexFunc(rawPath, func(m message.Message) bool { return m.ID == cut.firstKeptEntryID }); kept >= 0 {
		cut.keptTokens += estimateTokens(message.FilterBranchPathForContext(rawPath[kept:]))
	}
	return cut
}

func estimateTokens(msgs []message.Message) int {
	total := 0
	for _, m := range msgs {
		total += message.EstimateMessageTokens(m)
	}
	return total
}
