package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"slices"
	"strings"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

// Images are fitted with imagefit where they enter a session, so they are
// stored and sent fitted: attachments in Run, tool responses by
// imageFitTool, and history stored before fitting by fitHistory. An image
// that can't be fitted goes out as text saying why, since an oversized
// image sent as it is fails every later request in the session.

// fitImage fits data when it is an image.
func fitImage(data []byte, mediaType string) ([]byte, string, error) {
	if len(data) == 0 || !strings.HasPrefix(mediaType, "image/") {
		return data, mediaType, nil
	}
	return imagefit.Fit(data, mediaType)
}

func omittedImage(err error) string {
	return fmt.Sprintf("[Image omitted: %v]", err)
}

// fitAttachments returns attachments with each image fitted. One that
// can't be fitted becomes a text attachment saying why.
func fitAttachments(attachments []message.Attachment) []message.Attachment {
	out := slices.Clone(attachments)
	for i, attachment := range out {
		data, mediaType, err := fitImage(attachment.Content, attachment.MimeType)
		if err != nil {
			data, mediaType = []byte(omittedImage(err)), "text/plain"
		}
		out[i].Content, out[i].MimeType = data, mediaType
	}
	return out
}

// fitToolImages wraps each tool so the images it returns are fitted.
func fitToolImages(agentTools []fantasy.AgentTool) []fantasy.AgentTool {
	out := make([]fantasy.AgentTool, len(agentTools))
	for i, tool := range agentTools {
		out[i] = imageFitTool{AgentTool: tool}
	}
	return out
}

type imageFitTool struct {
	fantasy.AgentTool
}

func (t imageFitTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	resp, err := t.AgentTool.Run(ctx, call)
	if err != nil || len(resp.Data) == 0 {
		return resp, err
	}
	data, mediaType, fitErr := fitImage(resp.Data, resp.MediaType)
	if fitErr != nil {
		text := omittedImage(fitErr)
		if resp.Content != "" {
			text = resp.Content + "\n" + text
		}
		omitted := fantasy.NewTextResponse(text)
		omitted.Metadata = resp.Metadata
		return omitted, nil
	}
	resp.Data, resp.MediaType = data, mediaType
	return resp, nil
}

// fitHistory returns msgs with every image in a file part or tool result
// fitted, for sessions stored before images were fitted on the way in.
// msgs and the messages it holds are never modified.
func fitHistory(msgs []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = msg
		var content []fantasy.MessagePart
		for j, part := range msg.Content {
			fitted, changed := fitHistoryPart(part)
			if !changed {
				continue
			}
			if content == nil {
				content = slices.Clone(msg.Content)
			}
			content[j] = fitted
		}
		if content != nil {
			out[i].Content = content
		}
	}
	return out
}

func fitHistoryPart(part fantasy.MessagePart) (fantasy.MessagePart, bool) {
	if file, ok := fantasy.AsMessagePart[fantasy.FilePart](part); ok {
		data, mediaType, err := fitImage(file.Data, file.MediaType)
		switch {
		case err != nil:
			return fantasy.TextPart{Text: omittedImage(err)}, true
		case mediaType == file.MediaType && bytes.Equal(data, file.Data):
			return part, false
		}
		file.Data, file.MediaType = data, mediaType
		return file, true
	}
	result, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
	if !ok {
		return part, false
	}
	media, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](result.Output)
	if !ok || !strings.HasPrefix(media.MediaType, "image/") {
		return part, false
	}
	// Read the header first: most stored images already fit, and decoding
	// every one in full on every run adds up in a long session.
	cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(media.Data)))
	if err == nil && max(cfg.Width, cfg.Height) <= imagefit.MaxSide {
		return part, false
	}
	raw, err := base64.StdEncoding.DecodeString(media.Data)
	if err != nil {
		result.Output = fantasy.ToolResultOutputContentText{Text: omittedImage(fmt.Errorf("decode base64: %w", err))}
		return result, true
	}
	data, mediaType, err := fitImage(raw, media.MediaType)
	switch {
	case err != nil:
		result.Output = fantasy.ToolResultOutputContentText{Text: omittedImage(err)}
		return result, true
	case mediaType == media.MediaType && bytes.Equal(data, raw):
		return part, false
	}
	media.Data, media.MediaType = base64.StdEncoding.EncodeToString(data), mediaType
	result.Output = media
	return result, true
}
