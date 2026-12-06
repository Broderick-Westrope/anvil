// Package imagefit downscales images to dimensions every model provider
// accepts.
package imagefit

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // Registers the GIF decoder.
	"image/jpeg"
	"image/png"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp" // Registers the WebP decoder.
)

// MaxSide is the longest side, in pixels, of an image sent to a model. It
// is the largest image Claude 4.7 and later models read at full resolution
// (older models downscale further themselves) and stays under the 3000px
// cap the Anthropic API applies to every image once a request holds more
// than 20.
const MaxSide = 2576

// maxPixels bounds the pixels Fit decodes, and so its memory, at the area
// of the largest image the Anthropic API accepts (8000x8000). Fit reports
// an error for an image over it rather than decoding it.
const maxPixels = 8000 * 8000

// maxPNGBytes keeps a fitted PNG under 5MB once base64 encoded, the
// smallest per-image limit among providers (Bedrock). PNG stores photos
// poorly, so a photo past it goes out as JPEG instead.
const maxPNGBytes = 3_700_000

// Fit returns data as it should be sent to a model: unchanged when it is
// not an image this package can read or already fits within MaxSide, and
// otherwise downscaled to fit, or an error when it can't be. A downscaled
// JPEG stays JPEG, turned upright by its EXIF orientation since
// re-encoding drops the tag. Every other format becomes PNG, since Go
// can't encode GIF frames or WebP, or JPEG on white when the PNG would be
// over maxPNGBytes.
func Fit(data []byte, mediaType string) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || max(cfg.Width, cfg.Height) <= MaxSide {
		return data, mediaType, nil
	}
	// In int64 so the product can't overflow on 32-bit builds.
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, "", fmt.Errorf("%dx%d is too large to send", cfg.Width, cfg.Height)
	}

	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, "", fmt.Errorf("decode %dx%d %s: %w", cfg.Width, cfg.Height, format, err)
	}
	return encode(imaging.Fit(img, MaxSide, MaxSide, imaging.Lanczos), format, maxPNGBytes)
}

// encode encodes img as a JPEG when format is jpeg, and otherwise as a
// PNG, or as a JPEG on white when the PNG would be over maxPNG bytes.
func encode(img image.Image, format string, maxPNG int) ([]byte, string, error) {
	var buf bytes.Buffer
	if format != "jpeg" {
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", fmt.Errorf("encode png: %w", err)
		}
		if buf.Len() <= maxPNG {
			return buf.Bytes(), "image/png", nil
		}
		buf.Reset()
		bounds := img.Bounds()
		img = imaging.Overlay(imaging.New(bounds.Dx(), bounds.Dy(), color.White), img, image.Point{}, 1)
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, "", fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), "image/jpeg", nil
}
