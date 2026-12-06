package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"slices"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

// Images are fitted with imagefit where they enter a session, so they are
// stored and sent fitted: attachments in Run, tool responses by
// imageFitTool, and any unfitted image left in history by fitHistory. An
// image that can't be fitted goes out as text saying why, since an
// oversized image sent as it is fails every later request in the session.

// omitImage returns the text sent in place of an image that can't be
// fitted, after any text that came with it.
func omitImage(text string, err error) string {
	slog.Warn("Image omitted from request", "error", err)
	omitted := fmt.Sprintf("[Image omitted: %v]", err)
	if text == "" {
		return omitted
	}
	return text + "\n" + omitted
}

// fitAttachments returns attachments with each image fitted. One that
// can't be fitted becomes a text attachment saying why; its image is not
// kept.
func fitAttachments(attachments []message.Attachment) []message.Attachment {
	out := slices.Clone(attachments)
	for i, attachment := range out {
		data, mediaType, err := imagefit.Fit(attachment.Content, attachment.MimeType)
		if err != nil {
			data, mediaType = []byte(omitImage("", err)), "text/plain"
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

// Run fits the image the tool returns. One that can't be fitted turns the
// response into text saying why, keeping its other fields, such as
// Metadata and StopTurn.
func (t imageFitTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	resp, err := t.AgentTool.Run(ctx, call)
	if err != nil {
		return resp, err
	}
	data, mediaType, err := imagefit.Fit(resp.Data, resp.MediaType)
	if err != nil {
		resp.Type, resp.Content = "text", omitImage(resp.Content, err)
		resp.Data, resp.MediaType = nil, ""
		return resp, nil
	}
	resp.Data, resp.MediaType = data, mediaType
	return resp, nil
}

// fitHistory returns msgs with every image in a file part or tool result
// fitted, since history can hold unfitted images that every request
// would resend. msgs and the messages it holds are never modified.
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
		data, mediaType, err := imagefit.Fit(file.Data, file.MediaType)
		switch {
		case err != nil:
			return fantasy.TextPart{Text: omitImage("", err)}, true
		case bytes.Equal(data, file.Data):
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
	if !ok {
		return part, false
	}
	// Stored tool results with invalid base64 never reach here as media:
	// message.ToolResult replaces them with text.
	raw, err := base64.StdEncoding.DecodeString(media.Data)
	if err != nil {
		return part, false
	}
	data, mediaType, err := imagefit.Fit(raw, media.MediaType)
	switch {
	case err != nil:
		result.Output = fantasy.ToolResultOutputContentText{Text: omitImage(media.Text, err)}
		return result, true
	case bytes.Equal(data, raw):
		return part, false
	}
	media.Data, media.MediaType = base64.StdEncoding.EncodeToString(data), mediaType
	result.Output = media
	return result, true
}
