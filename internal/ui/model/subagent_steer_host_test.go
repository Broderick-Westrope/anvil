package model

import (
	"fmt"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/stretchr/testify/require"
)

func TestRunningToolIsTheNewestCallStillRunning(t *testing.T) {
	t.Parallel()
	com := common.DefaultCommon(nil)
	n := 0
	tool := func(name string, done bool) chat.MessageItem {
		n++
		id := fmt.Sprintf("tc%d", n)
		var result *message.ToolResult
		if done {
			result = &message.ToolResult{ToolCallID: id, Content: "ok"}
		}
		return chat.NewToolMessageItem(com.Styles, "msg", message.ToolCall{ID: id, Name: name, Input: "{}"}, result, false, chat.ToolItemOptions{})
	}
	running := func(name string) chat.MessageItem { return tool(name, false) }
	finished := func(name string) chat.MessageItem { return tool(name, true) }
	canceled := func(name string) chat.MessageItem {
		n++
		return chat.NewToolMessageItem(com.Styles, "msg", message.ToolCall{ID: fmt.Sprintf("tc%d", n), Name: name, Input: "{}"}, nil, true, chat.ToolItemOptions{})
	}
	assistant := func() chat.MessageItem {
		n++
		return chat.NewAssistantMessageItem(com.Styles, &message.Message{ID: fmt.Sprintf("a%d", n), Role: message.Assistant})
	}
	behind := func(oldest chat.MessageItem, count int) []chat.MessageItem {
		items := []chat.MessageItem{oldest}
		for range count {
			items = append(items, finished("view"))
		}
		return items
	}

	tests := map[string]struct {
		items []chat.MessageItem
		want  string
	}{
		"no items":                   {},
		"the only item":              {items: []chat.MessageItem{running("bash")}, want: "Bash"},
		"behind finished calls":      {items: []chat.MessageItem{running("bash"), finished("view"), canceled("grep"), assistant()}, want: "Bash"},
		"the newest of two":          {items: []chat.MessageItem{running("bash"), running("grep")}, want: "Grep"},
		"none running":               {items: []chat.MessageItem{finished("bash"), canceled("grep")}},
		"a call with no name":        {items: []chat.MessageItem{running("bash"), running("")}},
		"thirty items back":          {items: behind(running("bash"), 29), want: "Bash"},
		"past the thirty items read": {items: behind(running("bash"), 30)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := NewChat(com)
			c.SetMessages(tc.items...)
			require.Equal(t, tc.want, runningTool(c))
		})
	}
}

func TestRunningToolOfNoChat(t *testing.T) {
	t.Parallel()
	require.Empty(t, runningTool(nil))
}

func TestViewedSubagentDescribesTheDrilledInChat(t *testing.T) {
	t.Parallel()
	u, _ := newJobsTestUI(nil)
	sub := NewChat(u.com)
	sub.SetMessages(chat.NewToolMessageItem(u.com.Styles, "msg", message.ToolCall{ID: "tc1", Name: "bash", Input: "{}"}, nil, false, chat.ToolItemOptions{}))
	u.drillStack = []drillInEntry{{chat: NewChat(u.com)}, {sessionID: "msg$$child", label: "Fixer: Add rollback", chat: sub}}

	v := uiHost{u}.ViewedSubagent()

	require.Equal(t, "Fixer: Add rollback", v.label)
	require.Equal(t, "Bash", v.tool)
}
