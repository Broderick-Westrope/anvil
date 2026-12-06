package model

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/stretchr/testify/require"
)

var gapStart = jobsTestNow.Add(-24 * time.Hour)

func gapUserMsg(id string, created time.Time) message.Message {
	return message.Message{
		ID:        id,
		Role:      message.User,
		SessionID: "s1",
		CreatedAt: created.Unix(),
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}
}

func gapAssistantMsg(id string, created, finished time.Time) message.Message {
	return message.Message{
		ID:        id,
		Role:      message.Assistant,
		SessionID: "s1",
		CreatedAt: created.Unix(),
		Parts: []message.ContentPart{
			message.TextContent{Text: "done"},
			message.Finish{Reason: message.FinishReasonMaxTokens, Time: finished.Unix()},
		},
	}
}

func chatItemIDs(c *Chat) []string {
	var ids []string
	for _, item := range c.MessageItems() {
		ids = append(ids, item.ID())
	}
	return ids
}

func createdEvent(msg message.Message) pubsub.Event[message.Message] {
	return pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: msg}
}

// gapSession is a prompt, a reply finished ten minutes later, and a prompt
// sent two hours after that.
func gapSession() []message.Message {
	return []message.Message{
		gapUserMsg("u1", gapStart),
		gapAssistantMsg("a1", gapStart, gapStart.Add(10*time.Minute)),
		gapUserMsg("u2", gapStart.Add(130*time.Minute)),
	}
}

func TestGapRules(t *testing.T) {
	t.Parallel()

	t.Run("loading a session places a rule before a late prompt", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		require.Equal(t,
			[]string{"u1", "a1", chat.GapRuleID("u2"), "u2"},
			chatItemIDs(u.chat))
	})

	t.Run("reloading a session doesn't duplicate rules", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		u.setSessionMessages(gapSession())
		require.Equal(t, 4, u.chat.Len())
	})

	t.Run("a live prompt after the threshold gets a rule once", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		late := gapUserMsg("u3", gapStart.Add(160*time.Minute))
		_, _ = u.Update(createdEvent(late))
		_, _ = u.Update(createdEvent(late))
		ids := chatItemIDs(u.chat)
		require.Equal(t, []string{chat.GapRuleID("u3"), "u3"}, ids[len(ids)-2:])
		require.Equal(t, 6, u.chat.Len())
	})

	t.Run("a live prompt under the threshold gets none", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		_, _ = u.Update(createdEvent(gapUserMsg("u3", gapStart.Add(160*time.Minute-time.Second))))
		require.Nil(t, u.chat.MessageItem(chat.GapRuleID("u3")))
	})

	t.Run("a live prompt measures from a reply's update", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession()[:2])
		reply := gapAssistantMsg("a2", gapStart.Add(15*time.Minute), gapStart.Add(15*time.Minute))
		reply.Parts = reply.Parts[:1]
		_, _ = u.Update(createdEvent(reply))
		reply = gapAssistantMsg("a2", gapStart.Add(15*time.Minute), gapStart.Add(time.Hour))
		_, _ = u.Update(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: reply})
		_, _ = u.Update(createdEvent(gapUserMsg("u3", gapStart.Add(80*time.Minute))))
		require.Nil(t, u.chat.MessageItem(chat.GapRuleID("u3")))
	})

	t.Run("a new chat has no earlier message to measure from", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		u.chat.ClearMessages()
		_, _ = u.Update(createdEvent(gapUserMsg("u3", gapStart.Add(5*time.Hour))))
		require.Equal(t, []string{"u3"}, chatItemIDs(u.chat))
	})

	t.Run("deleting a prompt removes its rule", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.setSessionMessages(gapSession())
		_, _ = u.Update(pubsub.Event[message.Message]{Type: pubsub.DeletedEvent, Payload: gapUserMsg("u2", gapStart)})
		require.Equal(t, []string{"u1", "a1"}, chatItemIDs(u.chat))
		require.Nil(t, u.chat.MessageItem(chat.GapRuleID("u2")))
	})

	t.Run("selection steps over the rule", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		u.chat.SetSize(80, 40)
		u.setSessionMessages(gapSession())
		require.Equal(t, "u2", selectedID(t, u.chat))
		u.chat.SelectPrev()
		require.Equal(t, "a1", selectedID(t, u.chat))
		u.chat.SelectNext()
		require.Equal(t, "u2", selectedID(t, u.chat))
	})

	t.Run("drill-in sessions get rules on load and live", func(t *testing.T) {
		t.Parallel()
		u, _ := newJobsTestUI(nil)
		child := NewChat(u.com)
		u.drillStack = []drillInEntry{{sessionID: "child", chat: child}}
		msgs := gapSession()
		for i := range msgs {
			msgs[i].SessionID = "child"
		}
		_, _ = u.Update(agentDrillInSessionLoadedMsg{sessionID: "child", messages: msgs})
		require.Equal(t, []string{"u1", "a1", chat.GapRuleID("u2"), "u2"}, chatItemIDs(child))

		late := gapUserMsg("u3", gapStart.Add(160*time.Minute))
		late.SessionID = "child"
		_, _ = u.Update(createdEvent(late))
		require.NotNil(t, child.MessageItem(chat.GapRuleID("u3")))
	})
}

func selectedID(t *testing.T, c *Chat) string {
	t.Helper()
	item, ok := c.SelectedItem().(chat.MessageItem)
	require.True(t, ok)
	return item.ID()
}
