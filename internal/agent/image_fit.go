package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"strings"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
)

// imageFitter downscales every image in a request with imagefit. Fantasy
// rebuilds each step's request from the run's start, so it remembers each
// source image's result and a run resizes an image once, not every step.
type imageFitter struct {
	fitted map[[sha256.Size]byte]fittedImage
}

// fittedImage is an image's fitted form: data for a file part, or encoded
// as base64 for a tool result. changed is false, and the rest empty, when
// the image goes out as it came.
type fittedImage struct {
	data      []byte
	encoded   string
	mediaType string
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
		if !fitted.changed {
			return part, false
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
	if !fitted.changed {
		return part, false
	}
	media.Data, media.MediaType = fitted.encoded, fitted.mediaType
	result.Output = media
	return result, true
}

// fit returns the fitted form of data, which is base64 text when encoded
// is set, remembering it for later steps. Anything that isn't an image, or that fails to fit, comes back
// unchanged so the request still goes out.
func (f *imageFitter) fit(data []byte, mediaType string, encoded bool) fittedImage {
	if len(data) == 0 || !strings.HasPrefix(mediaType, "image/") {
		return fittedImage{}
	}
	key := sha256.Sum256(append([]byte(mediaType+"\x00"), data...))
	if fitted, ok := f.fitted[key]; ok {
		return fitted
	}
	fitted := fitImage(data, mediaType, encoded)
	if f.fitted == nil {
		f.fitted = make(map[[sha256.Size]byte]fittedImage)
	}
	f.fitted[key] = fitted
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
	if err != nil {
		slog.Warn("Failed to fit image, sending it as it is", "media_type", mediaType, "error", err)
		return fittedImage{}
	}
	if outType == mediaType && bytes.Equal(out, raw) {
		return fittedImage{}
	}
	if encoded {
		return fittedImage{encoded: base64.StdEncoding.EncodeToString(out), mediaType: outType, changed: true}
	}
	return fittedImage{data: out, mediaType: outType, changed: true}
}
