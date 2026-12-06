// Package imagefit downscales images to a size every model provider accepts.
package imagefit

import (
	"bytes"
	"fmt"
	"image"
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

// maxPixels bounds the images Fit decodes, at about 400MB of pixels, so a
// huge image can't exhaust memory on every request that resends it. The
// API rejects anything over 8000px a side, so these fail there instead.
const maxPixels = 100_000_000

// Fit returns data as it should be sent to a model: unchanged when it is
// not an image this package can read or already fits within MaxSide, and
// otherwise downscaled to fit. A downscaled JPEG stays JPEG, turned upright
// by its EXIF orientation since re-encoding drops the tag; every other
// format becomes PNG, since Go can't encode GIF frames or WebP.
func Fit(data []byte, mediaType string) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || max(cfg.Width, cfg.Height) <= MaxSide || cfg.Width*cfg.Height > maxPixels {
		return data, mediaType, nil
	}

	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, "", fmt.Errorf("decode %dx%d %s: %w", cfg.Width, cfg.Height, format, err)
	}
	scaled := imaging.Fit(img, MaxSide, MaxSide, imaging.Lanczos)

	var buf bytes.Buffer
	if format == "jpeg" {
		err = jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 90})
		mediaType = "image/jpeg"
	} else {
		err = png.Encode(&buf, scaled)
		mediaType = "image/png"
	}
	if err != nil {
		return nil, "", fmt.Errorf("encode %s: %w", mediaType, err)
	}
	return buf.Bytes(), mediaType, nil
}
