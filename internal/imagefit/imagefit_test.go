package imagefit_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/imagefit"
	"github.com/stretchr/testify/require"
)

func solid(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 200, G: 40, B: 90, A: 255}), image.Point{}, draw.Src)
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
	// A JPEG would come back different if it were decoded and encoded
	// again, so it shows Fit didn't.
	tests := map[string]struct {
		data      []byte
		mediaType string
	}{
		"png at the limit":  {data: encodePNG(t, imagefit.MaxSide, 40), mediaType: "image/png"},
		"jpeg at the limit": {data: encodeJPEG(t, imagefit.MaxSide, 40), mediaType: "image/jpeg"},
		"tall jpeg":         {data: encodeJPEG(t, 40, imagefit.MaxSide), mediaType: "image/jpeg"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, mediaType, err := imagefit.Fit(tc.data, tc.mediaType)

			require.NoError(t, err)
			require.Equal(t, tc.mediaType, mediaType)
			require.Equal(t, tc.data, out)
		})
	}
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
		"both sides": {width: 3000, height: 2900, wantWidth: imagefit.MaxSide, wantHeight: 2490},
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

// withOrientation inserts an EXIF APP1 segment carrying orientation into a
// JPEG, as a phone camera writes it.
func withOrientation(data []byte, orientation byte) []byte {
	tiff := []byte{
		'M', 'M', 0, 42, 0, 0, 0, 8, // Big-endian header, first IFD at 8.
		0, 1, // One entry.
		0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, orientation, 0, 0, // Orientation, SHORT.
		0, 0, 0, 0, // No next IFD.
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	length := len(payload) + 2
	segment := append([]byte{0xFF, 0xE1, byte(length >> 8), byte(length)}, payload...)
	out := append([]byte{}, data[:2]...)
	out = append(out, segment...)
	return append(out, data[2:]...)
}

func TestFitAppliesEXIFOrientation(t *testing.T) {
	t.Parallel()
	rotated := withOrientation(encodeJPEG(t, 3000, 100), 6)

	out, _, err := imagefit.Fit(rotated, "image/jpeg")

	require.NoError(t, err)
	width, height, _ := size(t, out)
	require.Equal(t, imagefit.MaxSide, height, "a 90 degree orientation makes the image tall")
	require.Less(t, width, height)
}

func TestFitRejectsImagesTooLargeToDecodeSafely(t *testing.T) {
	t.Parallel()
	header := encodePNG(t, 1, 1)[:33]
	binary.BigEndian.PutUint32(header[16:], 30000)
	binary.BigEndian.PutUint32(header[20:], 30000)
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
	_, _, err := image.DecodeConfig(bytes.NewReader(header))
	require.NoError(t, err, "the header must read as a valid PNG")

	_, _, err = imagefit.Fit(header, "image/png")

	require.EqualError(t, err, "30000x30000 is too large to send")
}

func TestFitDecodesImagesAtThePixelLimit(t *testing.T) {
	t.Parallel()
	header := encodePNG(t, 1, 1)[:33]
	binary.BigEndian.PutUint32(header[16:], 8000)
	binary.BigEndian.PutUint32(header[20:], 8000)
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))

	_, _, err := imagefit.Fit(header, "image/png")

	require.ErrorContains(t, err, "decode 8000x8000 png", "an image of exactly the limit is decoded, and this one has no pixel data")
}
