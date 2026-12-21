package message_test

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func said(id string, role message.MessageRole, messageType message.MessageType, chars int) message.Message {
	return message.Message{
		ID: id, Role: role, MessageType: messageType,
		Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("x", chars)}},
	}
}

func TestKeepLastExchanges(t *testing.T) {
	t.Parallel()

	person := func(id string, chars int) message.Message {
		return said(id, message.User, message.MessageTypeMessage, chars)
	}
	notice := func(id string, chars int) message.Message {
		return said(id, message.User, message.MessageTypeJobEvent, chars)
	}
	reply := func(id string, chars int) message.Message {
		return said(id, message.Assistant, message.MessageTypeMessage, chars)
	}
	tests := map[string]struct {
		msgs []message.Message
		want string
	}{
		"empty": {msgs: nil, want: ""},
		"fewer exchanges than asked keeps everything": {
			msgs: []message.Message{person("p1", 40), reply("r1", 40), notice("n1", 40), reply("r2", 40)},
			want: "p1",
		},
		"starts at the third-last message from the person": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 40), person("p2", 40), reply("r2", 40),
				notice("n1", 40), reply("r3", 40), person("p3", 40), reply("r4", 40), person("p4", 40), reply("r5", 40),
			},
			want: "p2",
		},
		"notices and injections are not the person's": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 40),
				notice("n1", 40), said("i1", message.User, message.MessageTypeSubagentInjection, 40),
				person("p2", 40), notice("n2", 40), person("p3", 40),
			},
			want: "p1",
		},
		"the cap cuts at a user-role message inside it": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 4000), notice("n1", 40), reply("r2", 400),
				person("p2", 40), reply("r3", 40),
			},
			want: "n1",
		},
		"a message carrying an injection is not the person's": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 40),
				{ID: "i1", Role: message.User, MessageType: message.MessageTypeMessage, Parts: []message.ContentPart{
					message.InjectionContent{Text: strings.Repeat("x", 40)},
				}},
				person("p2", 40), person("p3", 40),
			},
			want: "p1",
		},
		"messages under the cap alone still add up past it": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 1200), person("p2", 40), reply("r2", 1200),
			},
			want: "p2",
		},
		"a tail exactly at the cap is within it": {
			msgs: []message.Message{person("p1", 40), person("p2", 40), reply("r1", 1920)},
			want: "p1",
		},
		"the first message counts toward the cap": {
			msgs: []message.Message{reply("r0", 4000), person("p1", 40), reply("r1", 40)},
			want: "p1",
		},
		"a cut inside the cap skips replies to the first user-role message": {
			msgs: []message.Message{person("p1", 40), reply("r1", 4000), reply("r2", 40), notice("n1", 40), person("p2", 40)},
			want: "n1",
		},
		"no user message at all keeps nothing": {
			msgs: []message.Message{reply("r1", 40), reply("r2", 40)},
			want: "",
		},
		"over the cap the first message can be the cut": {
			msgs: []message.Message{person("p1", 40), reply("r1", 4000)},
			want: "p1",
		},
		"over the cap with no user message inside it keeps the latest one": {
			msgs: []message.Message{
				person("p1", 40), reply("r1", 40), person("p2", 40), reply("r2", 4000),
			},
			want: "p2",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, message.KeepLastExchanges(tc.msgs, 3, 500))
		})
	}
}
