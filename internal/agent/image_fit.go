package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"strings"
	"sync"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/imagefit"
)

// imageFitBudget bounds each generation of fitted images an agent
// remembers, so it holds at most twice this.
const imageFitBudget = 32 << 20

// imageFitter downscales every image in a request with imagefit. Each
// request resends the whole history, so it remembers each source image's
// result and resizes an image once rather than on every step and turn.
//
// It keeps two generations: when the current one passes the budget it
// becomes the previous one, and an image found there moves back. Images a
// session still sends survive, while clearing everything at once would
// miss on every image of a history larger than the budget.
type imageFitter struct {
	budget int

	mu       sync.Mutex
	current  map[imageKey]fittedImage
	previous map[imageKey]fittedImage
	held     int
}

type imageKey [sha256.Size]byte

func newImageFitter(budget int) *imageFitter {
	return &imageFitter{budget: budget}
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
// is set, remembering it for later requests. Anything that isn't an image,
// or that fails to fit, comes back unchanged so the request still goes out.
func (f *imageFitter) fit(data []byte, mediaType string, encoded bool) fittedImage {
	if len(data) == 0 || !strings.HasPrefix(mediaType, "image/") {
		return fittedImage{}
	}
	hash := sha256.New()
	hash.Write([]byte(mediaType))
	hash.Write([]byte{0})
	hash.Write(data)
	var key imageKey
	hash.Sum(key[:0])

	if fitted, ok := f.lookup(key); ok {
		return fitted
	}
	// Fit outside the lock: it can take a tenth of a second, and every
	// session the agent serves shares the fitter.
	fitted := fitImage(data, mediaType, encoded)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store(key, fitted)
	return fitted
}

func (f *imageFitter) lookup(key imageKey) (fittedImage, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fitted, ok := f.current[key]; ok {
		return fitted, true
	}
	fitted, ok := f.previous[key]
	if ok {
		delete(f.previous, key)
		f.store(key, fitted)
	}
	return fitted, ok
}

// store adds an image to the current generation. f.mu must be held.
func (f *imageFitter) store(key imageKey, fitted fittedImage) {
	size := len(fitted.data) + len(fitted.encoded)
	if f.current == nil || f.held+size > f.budget {
		f.previous = f.current
		f.current = make(map[imageKey]fittedImage)
		f.held = 0
	}
	f.current[key] = fitted
	f.held += size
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
