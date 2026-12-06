package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func oversizedPNG(t *testing.T, width int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, 4))))
	return buf.Bytes()
}

// sentImages returns every image in a step's prompt, whether sent as a
// file part or as media in a tool result.
func sentImages(t *testing.T, prompt []fantasy.Message) [][]byte {
	t.Helper()
	var images [][]byte
	for _, msg := range prompt {
		for _, part := range msg.Content {
			if file, ok := fantasy.AsMessagePart[fantasy.FilePart](part); ok {
				images = append(images, file.Data)
			}
			result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				continue
			}
			if media, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](result.Output); ok {
				data, err := base64.StdEncoding.DecodeString(media.Data)
				require.NoError(t, err)
				images = append(images, data)
			}
		}
	}
	return images
}

// TestRunDownscalesOversizedImages pastes an oversized screenshot, has a
// tool return another, then runs again so both come back from the stored
// history, and summarizes the session. Every request must carry them
// within imagefit.MaxSide, or one oversized image fails every later
// request in the session, and must send the same bytes each time so the
// prompt cache still matches. The session stores them fitted, so later
// turns don't fit them again.
func TestRunDownscalesOversizedImages(t *testing.T) {
	t.Parallel()
	for name, provider := range map[string]string{
		"media in tool results": string(catwalk.InferenceProviderAnthropic),
		"media moved to user":   "openai",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess := newTestSession(t, env)
			model := &recordingModel{respond: func(call int) ([]fantasy.StreamPart, error) {
				if call == 0 {
					return toolCallReply("call_1", "shot", fantasy.Usage{InputTokens: 1}), nil
				}
				return textReply("done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 1}), nil
			}}
			shot := stepTool("shot", func(context.Context, int) fantasy.ToolResponse {
				return fantasy.NewImageResponse(oversizedPNG(t, 4000), "image/png")
			})
			a := turnAgent(env, model, "system", 200_000, shot)
			m := a.largeModel.Get()
			m.CatwalkCfg.SupportsImages = true
			m.ModelCfg.Provider = provider
			a.largeModel.Set(m)

			for _, prompt := range []string{"look", "again"} {
				var attachments []message.Attachment
				if prompt == "look" {
					attachments = []message.Attachment{{FileName: "paste.png", MimeType: "image/png", Content: oversizedPNG(t, 3392)}}
				}
				_, err := a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: prompt, Attachments: attachments, NonInteractive: true})
				require.NoError(t, err)
			}

			require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

			calls := model.recorded()
			require.Len(t, calls, 4)
			var last [][]byte
			for i, call := range calls {
				images := sentImages(t, call.Prompt)
				require.Len(t, images, min(i+1, 2), "call %d", i)
				for _, data := range images {
					cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
					require.NoError(t, err)
					require.Equal(t, imagefit.MaxSide, max(cfg.Width, cfg.Height), "call %d", i)
				}
				if last != nil {
					require.Equal(t, last, images[:len(last)], "call %d resent different bytes", i)
				}
				last = images
			}

			msgs, err := env.messages.List(t.Context(), sess.ID)
			require.NoError(t, err)
			var stored [][]byte
			for _, msg := range msgs {
				for _, attachment := range msg.BinaryContent() {
					stored = append(stored, attachment.Data)
				}
				for _, result := range msg.ToolResults() {
					if result.Data != "" {
						data, err := base64.StdEncoding.DecodeString(result.Data)
						require.NoError(t, err)
						stored = append(stored, data)
					}
				}
			}
			require.Equal(t, last, stored, "the session stores what was sent")
		})
	}
}

// tooLargePNG is a valid PNG header claiming 30000x30000 pixels.
func tooLargePNG(t *testing.T) []byte {
	t.Helper()
	header := oversizedPNG(t, 1)[:33]
	binary.BigEndian.PutUint32(header[16:], 30000)
	binary.BigEndian.PutUint32(header[20:], 30000)
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
	return header
}

// TestRunOmitsImagesTooLargeToSend sends a placeholder in place of an
// image the API would reject on every request.
func TestRunOmitsImagesTooLargeToSend(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess := newTestSession(t, env)
	model := &recordingModel{respond: func(call int) ([]fantasy.StreamPart, error) {
		if call == 0 {
			return toolCallReply("call_1", "shot", fantasy.Usage{InputTokens: 1}), nil
		}
		return textReply("done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 1}), nil
	}}
	shot := stepTool("shot", func(context.Context, int) fantasy.ToolResponse {
		return fantasy.NewImageResponse(tooLargePNG(t), "image/png")
	})
	a := turnAgent(env, model, "system", 200_000, shot)
	m := a.largeModel.Get()
	m.CatwalkCfg.SupportsImages = true
	m.ModelCfg.Provider = string(catwalk.InferenceProviderAnthropic)
	a.largeModel.Set(m)

	_, err := a.Run(t.Context(), SessionAgentCall{
		SessionID:      sess.ID,
		Prompt:         "look",
		Attachments:    []message.Attachment{{FilePath: "huge.png", FileName: "huge.png", MimeType: "image/png", Content: tooLargePNG(t)}},
		NonInteractive: true,
	})
	require.NoError(t, err)

	calls := model.recorded()
	require.Len(t, calls, 2)
	prompt := calls[1].Prompt
	require.Empty(t, sentImages(t, prompt))
	const placeholder = "[Image omitted: 30000x30000 is too large to send]"
	var texts []string
	for _, msg := range prompt {
		texts = append(texts, textOf(msg))
		for _, part := range msg.Content {
			if result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok {
				text, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Output)
				require.True(t, ok)
				require.Equal(t, placeholder, text.Text)
			}
		}
	}
	require.Contains(t, strings.Join(texts, "\n"), "<file path='huge.png'>\n\n"+placeholder)
}

// TestRunFitsImagesStoredBeforeFitting sends a session whose history holds
// an unfitted image, as sessions that hit the bug do.
func TestRunFitsImagesStoredBeforeFitting(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess := newTestSession(t, env)
	_, err := env.messages.Create(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "it seems to be executing as normal"},
			message.BinaryContent{Path: "shot.png", MIMEType: "image/png", Data: oversizedPNG(t, 3392)},
		},
	})
	require.NoError(t, err)
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
		return textReply("done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 1}), nil
	}}
	a := turnAgent(env, model, "system", 200_000)
	m := a.largeModel.Get()
	m.CatwalkCfg.SupportsImages = true
	a.largeModel.Set(m)

	_, err = a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "again", NonInteractive: true})
	require.NoError(t, err)

	calls := model.recorded()
	require.Len(t, calls, 1)
	images := sentImages(t, calls[0].Prompt)
	require.Len(t, images, 1)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(images[0]))
	require.NoError(t, err)
	require.Equal(t, imagefit.MaxSide, cfg.Width)
}

func TestFitHistoryLeavesItsInputAndNonImagesAlone(t *testing.T) {
	t.Parallel()
	big := oversizedPNG(t, 3000)
	pdf := []byte("%PDF-1.7")
	small := oversizedPNG(t, 100)
	input := []fantasy.Message{{
		Role: fantasy.MessageRoleUser,
		Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "look"},
			fantasy.FilePart{Filename: "big.png", Data: big, MediaType: "image/png"},
			fantasy.FilePart{Filename: "doc.pdf", Data: pdf, MediaType: "application/pdf"},
			fantasy.FilePart{Filename: "small.png", Data: small, MediaType: "image/png"},
		},
	}}
	input = append(input, fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
		fantasy.ToolResultPart{ToolCallID: "call_1", Output: fantasy.ToolResultOutputContentMedia{
			Data: base64.StdEncoding.EncodeToString(big), MediaType: "image/png",
		}},
		fantasy.ToolResultPart{ToolCallID: "call_2", Output: fantasy.ToolResultOutputContentMedia{
			Data: base64.StdEncoding.EncodeToString(small), MediaType: "image/png",
		}},
	}})
	input = append(input, fantasy.Message{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{
		fantasy.TextPart{Text: "nothing to fit"},
		fantasy.FilePart{Filename: "small.png", Data: small, MediaType: "image/png"},
	}})
	original := cloneFantasyMessages(input)

	out := fitHistory(input)

	require.Equal(t, original, input)
	require.Same(t, &input[2].Content[0], &out[2].Content[0], "a message with nothing to fit isn't copied")
	require.Equal(t, input[1].Content[1], out[1].Content[1])
	require.Equal(t, sentImages(t, out[:1])[0], sentImages(t, out[1:])[0], "a tool result fits like a file")
	require.Equal(t, input[0].Content[0], out[0].Content[0])
	require.Equal(t, input[0].Content[2], out[0].Content[2])
	require.Equal(t, input[0].Content[3], out[0].Content[3])
	fitted, ok := fantasy.AsMessagePart[fantasy.FilePart](out[0].Content[1])
	require.True(t, ok)
	require.Equal(t, "big.png", fitted.Filename)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(fitted.Data))
	require.NoError(t, err)
	require.Equal(t, imagefit.MaxSide, cfg.Width)
}

// TestFitHistoryOmitsOversizedImagesItCannotDecode replaces an image whose
// header is over the limit but whose pixels can't be read: sent as it is,
// it would fail every request.
func TestFitHistoryOmitsOversizedImagesItCannotDecode(t *testing.T) {
	t.Parallel()
	big := oversizedPNG(t, 3000)
	corrupt := big[:len(big)/2]
	input := []fantasy.Message{
		{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{
			fantasy.FilePart{Filename: "corrupt.png", Data: corrupt, MediaType: "image/png"},
		}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{ToolCallID: "call_1", Output: fantasy.ToolResultOutputContentMedia{
				Data: base64.StdEncoding.EncodeToString(corrupt), MediaType: "image/png", Text: "Screenshot",
			}},
		}},
	}

	out := fitHistory(input)

	text, ok := fantasy.AsMessagePart[fantasy.TextPart](out[0].Content[0])
	require.True(t, ok)
	require.True(t, strings.HasPrefix(text.Text, "[Image omitted: decode 3000x4 png"), text.Text)
	result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](out[1].Content[0])
	require.True(t, ok)
	require.Equal(t, "call_1", result.ToolCallID)
	output, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Output)
	require.True(t, ok)
	require.Equal(t, "Screenshot\n"+text.Text, output.Text, "the tool's text is kept")
}

func TestImageFitToolKeepsTextAndMetadataWhenItOmitsAnImage(t *testing.T) {
	t.Parallel()
	tool := fitToolImages([]fantasy.AgentTool{stepTool("shot", func(context.Context, int) fantasy.ToolResponse {
		resp := fantasy.NewImageResponse(tooLargePNG(t), "image/png")
		resp.Content = "Screenshot of the dashboard"
		resp.StopTurn = true
		return fantasy.WithResponseMetadata(resp, map[string]string{"path": "huge.png"})
	})})[0]

	resp, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "call_1", Name: "shot", Input: "{}"})

	require.NoError(t, err)
	require.Equal(t, "text", resp.Type)
	require.Equal(t, "Screenshot of the dashboard\n[Image omitted: 30000x30000 is too large to send]", resp.Content)
	require.Empty(t, resp.Data)
	require.Empty(t, resp.MediaType)
	require.True(t, resp.StopTurn)
	require.JSONEq(t, `{"path":"huge.png"}`, resp.Metadata)
}

func TestImageFitToolPassesOtherResponsesThrough(t *testing.T) {
	t.Parallel()
	pdf := fantasy.NewMediaResponse([]byte("%PDF-1.7"), "application/pdf")
	cancelled := errors.New("context canceled")
	tests := map[string]struct {
		resp fantasy.ToolResponse
		err  error
	}{
		"text":      {resp: fantasy.NewTextResponse("ok")},
		"pdf":       {resp: pdf},
		"small png": {resp: fantasy.NewImageResponse(oversizedPNG(t, 100), "image/png")},
		"error":     {resp: fantasy.NewImageResponse(oversizedPNG(t, 3000), "image/png"), err: cancelled},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := fitToolImages([]fantasy.AgentTool{fantasy.NewAgentTool("shot", "Test tool.",
				func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					return tc.resp, tc.err
				})})[0]

			resp, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "call_1", Name: "shot", Input: "{}"})

			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.resp, resp)
		})
	}
}
