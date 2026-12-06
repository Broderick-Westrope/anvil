// Package imagefit downscales images to a size every model provider accepts.
package imagefit

import (
	"bytes"
	"errors"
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

// maxPixels bounds the images Fit decodes, so a huge image can't exhaust
// memory on every request that resends it.
const maxPixels = 100_000_000

// ErrTooLarge reports an image over maxPixels, which Fit won't decode. The
// Anthropic API rejects anything over 8000px a side anyway, so such an
// image can't be sent as it is either.
var ErrTooLarge = errors.New("image too large to fit")

// maxPNGBytes keeps a fitted PNG under 5MB once base64 encoded, the
// smallest per-image limit among providers (Bedrock). PNG stores photos
// poorly, so a photo past it goes out as JPEG instead.
const maxPNGBytes = 3_700_000

// Fit returns data as it should be sent to a model: unchanged when it is
// not an image this package can read or already fits within MaxSide, and
// otherwise downscaled to fit. A downscaled JPEG stays JPEG, turned upright
// by its EXIF orientation since re-encoding drops the tag. Every other
// format becomes PNG, since Go can't encode GIF frames or WebP, or JPEG on
// white when the PNG would be over maxPNGBytes.
func Fit(data []byte, mediaType string) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || max(cfg.Width, cfg.Height) <= MaxSide {
		return data, mediaType, nil
	}
	if cfg.Width*cfg.Height > maxPixels {
		return nil, "", fmt.Errorf("%dx%d %s: %w", cfg.Width, cfg.Height, format, ErrTooLarge)
	}

	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, "", fmt.Errorf("decode %dx%d %s: %w", cfg.Width, cfg.Height, format, err)
	}
	var scaled image.Image = imaging.Fit(img, MaxSide, MaxSide, imaging.Lanczos)

	var buf bytes.Buffer
	if format != "jpeg" {
		if err := png.Encode(&buf, scaled); err != nil {
			return nil, "", fmt.Errorf("encode png: %w", err)
		}
		if buf.Len() <= maxPNGBytes {
			return buf.Bytes(), "image/png", nil
		}
		buf.Reset()
		bounds := scaled.Bounds()
		scaled = imaging.Overlay(imaging.New(bounds.Dx(), bounds.Dy(), color.White), scaled, image.Point{}, 1)
	}
	if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 90}); err != nil {
		return nil, "", fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), "image/jpeg", nil
}
