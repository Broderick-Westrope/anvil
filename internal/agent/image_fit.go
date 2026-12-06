package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

// imageFitter fits the images a turn sends and stores with imagefit.
// Fantasy rebuilds each step's request from the run's start, so it
// remembers each source image's result and resizes an image once per turn
// rather than on every step. Images are stored fitted, so later turns only
// read their headers. Parallel tool calls share it.
type imageFitter struct {
	mu     sync.Mutex
	fitted map[[sha256.Size]byte]fittedImage
}

func newImageFitter() *imageFitter {
	return &imageFitter{fitted: make(map[[sha256.Size]byte]fittedImage)}
}

// fittedImage is an image's fitted form: data for a file part, or encoded
// as base64 for a tool result. omitted is the text sent in place of an
// image that can't be sent at all. changed is false, and the rest empty,
// when the image goes out as it came.
type fittedImage struct {
	data      []byte
	encoded   string
	mediaType string
	omitted   string
	changed   bool
}

// messages returns msgs with every image in a file part or tool result
// fitted. msgs and the messages it holds are never modified.
func (f *imageFitter) messages(msgs []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = msg
		var content []fantasy.MessagePart
		for j, part := range msg.Content {
			fitted, changed := f.part(part)
			if !changed {
				continue
			}
			if content == nil {
				content = append([]fantasy.MessagePart(nil), msg.Content...)
			}
			content[j] = fitted
		}
		if content != nil {
			out[i].Content = content
		}
	}
	return out
}

func (f *imageFitter) part(part fantasy.MessagePart) (fantasy.MessagePart, bool) {
	if file, ok := fantasy.AsMessagePart[fantasy.FilePart](part); ok {
		fitted := f.fit(file.Data, file.MediaType, false)
		switch {
		case !fitted.changed:
			return part, false
		case fitted.omitted != "":
			return fantasy.TextPart{Text: fitted.omitted}, true
		}
		file.Data, file.MediaType = fitted.data, fitted.mediaType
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
	fitted := f.fit([]byte(media.Data), media.MediaType, true)
	switch {
	case !fitted.changed:
		return part, false
	case fitted.omitted != "":
		result.Output = fantasy.ToolResultOutputContentText{Text: fitted.omitted}
		return result, true
	}
	media.Data, media.MediaType = fitted.encoded, fitted.mediaType
	result.Output = media
	return result, true
}

// toolResult fits the image in a tool result before it's stored. One that
// can't be sent is stored as it came.
func (f *imageFitter) toolResult(result message.ToolResult) message.ToolResult {
	fitted := f.fit([]byte(result.Data), result.MIMEType, true)
	if fitted.changed && fitted.omitted == "" {
		result.Data, result.MIMEType = fitted.encoded, fitted.mediaType
	}
	return result
}

// fit returns the fitted form of data, which is base64 text when encoded
// is set, remembering it for later steps. Anything that isn't an image,
// or that fails to fit, comes back unchanged so the request still goes out.
func (f *imageFitter) fit(data []byte, mediaType string, encoded bool) fittedImage {
	if len(data) == 0 || !strings.HasPrefix(mediaType, "image/") {
		return fittedImage{}
	}
	hash := sha256.New()
	hash.Write([]byte(mediaType))
	hash.Write([]byte{0})
	hash.Write(data)
	var key [sha256.Size]byte
	hash.Sum(key[:0])

	f.mu.Lock()
	fitted, ok := f.fitted[key]
	f.mu.Unlock()
	if ok {
		return fitted
	}
	// Fit outside the lock, which parallel tool calls share: it can take a
	// tenth of a second.
	fitted = fitImage(data, mediaType, encoded)
	f.mu.Lock()
	f.fitted[key] = fitted
	f.mu.Unlock()
	return fitted
}

func fitImage(data []byte, mediaType string, encoded bool) fittedImage {
	raw := data
	if encoded {
		decoded, err := base64.StdEncoding.DecodeString(string(data))
		if err != nil {
			slog.Warn("Failed to decode image to fit it", "error", err)
			return fittedImage{}
		}
		raw = decoded
	}
	out, outType, err := imagefit.Fit(raw, mediaType)
	switch {
	case errors.Is(err, imagefit.ErrTooLarge):
		return fittedImage{omitted: "[Image omitted: " + err.Error() + "]", changed: true}
	case err != nil:
		slog.Warn("Failed to fit image, sending it as it is", "media_type", mediaType, "error", err)
		return fittedImage{}
	case outType == mediaType && bytes.Equal(out, raw):
		return fittedImage{}
	case encoded:
		return fittedImage{encoded: base64.StdEncoding.EncodeToString(out), mediaType: outType, changed: true}
	}
	return fittedImage{data: out, mediaType: outType, changed: true}
}

// fitAttachments returns attachments with each image fitted, so the
// session stores what the model is sent. An image that can't be fitted is
// kept as it came; the turn's imageFitter decides what to send for it.
func fitAttachments(attachments []message.Attachment) []message.Attachment {
	out := slices.Clone(attachments)
	for i, attachment := range out {
		if !attachment.IsImage() {
			continue
		}
		data, mediaType, err := imagefit.Fit(attachment.Content, attachment.MimeType)
		if err != nil {
			continue
		}
		out[i].Content, out[i].MimeType = data, mediaType
	}
	return out
}
