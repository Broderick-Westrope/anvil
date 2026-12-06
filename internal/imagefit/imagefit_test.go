package imagefit_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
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

func TestFitPassesThroughImagesTooLargeToDecodeSafely(t *testing.T) {
	t.Parallel()
	header := encodePNG(t, 1, 1)[:33]
	header[16], header[17], header[18], header[19] = 0, 0, 0x75, 0x30 // 30000 wide.
	header[20], header[21], header[22], header[23] = 0, 0, 0x75, 0x30 // 30000 tall.
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
	_, _, err := image.DecodeConfig(bytes.NewReader(header))
	require.NoError(t, err, "the header must read as a valid PNG")

	out, mediaType, err := imagefit.Fit(header, "image/png")

	require.NoError(t, err)
	require.Equal(t, "image/png", mediaType)
	require.Equal(t, header, out)
}

func TestFitFallsBackToJPEGWhenPNGIsTooLarge(t *testing.T) {
	t.Parallel()
	// A photo-like image, which PNG stores poorly: a 2576px fit is far
	// over the per-image limit some providers apply. Its top rows are
	// transparent, which JPEG can't hold.
	noise := image.NewNRGBA(image.Rect(0, 0, 2600, 2600))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range noise.Pix {
		noise.Pix[i] = uint8(rng.IntN(256))
	}
	for i := range noise.Stride * 100 {
		noise.Pix[i] = 0
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, noise))

	out, mediaType, err := imagefit.Fit(buf.Bytes(), "image/png")

	require.NoError(t, err)
	require.Equal(t, "image/jpeg", mediaType)
	img, format, err := image.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, "jpeg", format)
	require.Equal(t, imagefit.MaxSide, img.Bounds().Dx())
	r, g, b, _ := img.At(10, 10).RGBA()
	require.Greater(t, min(r, g, b), uint32(0xF000), "transparency becomes white, not black")
}

func TestFitDecodesImagesAtThePixelLimit(t *testing.T) {
	t.Parallel()
	header := encodePNG(t, 1, 1)[:33]
	binary.BigEndian.PutUint32(header[16:], 10000)
	binary.BigEndian.PutUint32(header[20:], 10000)
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))

	_, _, err := imagefit.Fit(header, "image/png")

	require.ErrorContains(t, err, "decode 10000x10000 png", "an image of exactly the limit is decoded, and this one has no pixel data")
}
