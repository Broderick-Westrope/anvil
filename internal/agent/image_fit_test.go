package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"sync"
	"testing"
	"unsafe"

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

// pasted is a request holding one oversized image a user pasted.
func pasted(t *testing.T, width int) []fantasy.Message {
	t.Helper()
	return []fantasy.Message{{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{
		fantasy.FilePart{Data: oversizedPNG(t, width), MediaType: "image/png"},
	}}}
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
				for _, binary := range msg.BinaryContent() {
					stored = append(stored, binary.Data)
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
		Attachments:    []message.Attachment{{FileName: "huge.png", MimeType: "image/png", Content: tooLargePNG(t)}},
		NonInteractive: true,
	})
	require.NoError(t, err)

	calls := model.recorded()
	require.Len(t, calls, 2)
	prompt := calls[1].Prompt
	require.Empty(t, sentImages(t, prompt))
	var omitted []string
	for _, msg := range prompt {
		for _, part := range msg.Content {
			if text, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok && strings.Contains(text.Text, "omitted") {
				omitted = append(omitted, text.Text)
			}
			if result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok {
				if text, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Output); ok {
					omitted = append(omitted, text.Text)
				}
			}
		}
	}
	require.Equal(t, []string{
		"[Image omitted: 30000x30000 is too large to send]",
		"[Image omitted: 30000x30000 is too large to send]",
	}, omitted)
}

func TestImageFitterLeavesItsInputAndNonImagesAlone(t *testing.T) {
	t.Parallel()
	big := oversizedPNG(t, 3000)
	corrupt := big[:len(big)/2]
	pdf := []byte("%PDF-1.7")
	input := []fantasy.Message{{
		Role: fantasy.MessageRoleUser,
		Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "look"},
			fantasy.FilePart{Filename: "big.png", Data: big, MediaType: "image/png"},
			fantasy.FilePart{Filename: "doc.pdf", Data: pdf, MediaType: "application/pdf"},
			fantasy.FilePart{Filename: "corrupt.png", Data: corrupt, MediaType: "image/png"},
		},
	}}
	original := cloneFantasyMessages(input)

	images := newImageFitter()
	out := images.messages(input)

	require.Equal(t, original, input)
	require.Equal(t, input[0].Content[0], out[0].Content[0])
	require.Equal(t, input[0].Content[2], out[0].Content[2])
	require.Equal(t, input[0].Content[3], out[0].Content[3], "an image that fails to fit goes out as it came")
	fitted, ok := fantasy.AsMessagePart[fantasy.FilePart](out[0].Content[1])
	require.True(t, ok)
	require.Equal(t, "big.png", fitted.Filename)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(fitted.Data))
	require.NoError(t, err)
	require.Equal(t, imagefit.MaxSide, cfg.Width)
}

func TestImageFitterResizesEachImageOnce(t *testing.T) {
	t.Parallel()
	media := fantasy.ToolResultPart{ToolCallID: "call_1", Output: fantasy.ToolResultOutputContentMedia{
		Data:      base64.StdEncoding.EncodeToString(oversizedPNG(t, 3000)),
		MediaType: "image/png",
	}}
	step := []fantasy.Message{{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{media}}}

	images := newImageFitter()
	first := images.messages(step)
	second := images.messages(step)

	firstMedia := first[0].Content[0].(fantasy.ToolResultPart).Output.(fantasy.ToolResultOutputContentMedia)
	secondMedia := second[0].Content[0].(fantasy.ToolResultPart).Output.(fantasy.ToolResultOutputContentMedia)
	require.NotEqual(t, media.Output, firstMedia)
	require.Same(t, unsafe.StringData(firstMedia.Data), unsafe.StringData(secondMedia.Data), "the second step reuses the first step's result")
}

func TestImageFitterIsSafeForConcurrentToolResults(t *testing.T) {
	t.Parallel()
	msgs := pasted(t, 3000)
	images := newImageFitter()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { images.messages(msgs) })
	}
	wg.Wait()
}
