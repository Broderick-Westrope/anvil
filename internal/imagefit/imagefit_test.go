package imagefit_test

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/stretchr/testify/require"
)

func solid(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.Set(x, y, color.RGBA{R: 200, G: 40, B: 90, A: 255})
		}
	}
	return img
}

func encodePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, solid(width, height)))
	return buf.Bytes()
}

func encodeJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, solid(width, height), nil))
	return buf.Bytes()
}

func encodeGIF(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, gif.Encode(&buf, solid(width, height), nil))
	return buf.Bytes()
}

func size(t *testing.T, data []byte) (int, int, string) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return cfg.Width, cfg.Height, format
}

func TestFitLeavesImagesWithinTheLimitUntouched(t *testing.T) {
	t.Parallel()
	data := encodePNG(t, imagefit.MaxSide, 40)

	out, mediaType, err := imagefit.Fit(data, "image/png")

	require.NoError(t, err)
	require.Equal(t, "image/png", mediaType)
	require.Equal(t, data, out)
}

func TestFitDownscalesToTheLongEdge(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		width, height         int
		wantWidth, wantHeight int
	}{
		"wide":       {width: 5152, height: 100, wantWidth: imagefit.MaxSide, wantHeight: 50},
		"tall":       {width: 100, height: 5152, wantWidth: 50, wantHeight: imagefit.MaxSide},
		"just over":  {width: imagefit.MaxSide + 1, height: 10, wantWidth: imagefit.MaxSide, wantHeight: 10},
		"both sides": {width: 6000, height: 3000, wantWidth: imagefit.MaxSide, wantHeight: 1288},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, mediaType, err := imagefit.Fit(encodePNG(t, tc.width, tc.height), "image/png")

			require.NoError(t, err)
			require.Equal(t, "image/png", mediaType)
			width, height, format := size(t, out)
			require.Equal(t, "png", format)
			require.InDelta(t, tc.wantWidth, width, 1)
			require.InDelta(t, tc.wantHeight, height, 1)
			require.Equal(t, imagefit.MaxSide, max(width, height))
		})
	}
}

func TestFitKeepsJPEGAsJPEG(t *testing.T) {
	t.Parallel()
	out, mediaType, err := imagefit.Fit(encodeJPEG(t, 3000, 100), "image/jpeg")

	require.NoError(t, err)
	require.Equal(t, "image/jpeg", mediaType)
	width, _, format := size(t, out)
	require.Equal(t, "jpeg", format)
	require.Equal(t, imagefit.MaxSide, width)
}

func TestFitReencodesOtherFormatsAsPNG(t *testing.T) {
	t.Parallel()
	out, mediaType, err := imagefit.Fit(encodeGIF(t, 3000, 100), "image/gif")

	require.NoError(t, err)
	require.Equal(t, "image/png", mediaType)
	width, _, format := size(t, out)
	require.Equal(t, "png", format)
	require.Equal(t, imagefit.MaxSide, width)
}

func TestFitPassesThroughDataItCannotRead(t *testing.T) {
	t.Parallel()
	data := []byte("%PDF-1.7 not an image")

	out, mediaType, err := imagefit.Fit(data, "application/pdf")

	require.NoError(t, err)
	require.Equal(t, "application/pdf", mediaType)
	require.Equal(t, data, out)
}

func TestFitReportsAnOversizedImageItCannotDecode(t *testing.T) {
	t.Parallel()
	data := encodePNG(t, 3000, 10)
	truncated := data[:len(data)/2]

	_, _, err := imagefit.Fit(truncated, "image/png")

	require.ErrorContains(t, err, "decode 3000x10 png")
}
