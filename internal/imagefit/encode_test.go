package imagefit

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// The PNG byte limit is tested here, below Fit, because pinning its
// boundary through Fit would need a downscaled image of an exact size.
func TestEncodeFallsBackToJPEGOnWhitePastThePNGLimit(t *testing.T) {
	t.Parallel()
	// Noise with a transparent top-left corner, which JPEG can't hold.
	img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.IntN(256))
	}
	for y := range 10 {
		for x := range 10 {
			img.SetNRGBA(x, y, color.NRGBA{})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	limit := buf.Len()

	out, mediaType, err := encode(img, "png", limit)
	require.NoError(t, err)
	require.Equal(t, "image/png", mediaType, "a PNG of exactly the limit stays PNG")
	require.Equal(t, buf.Bytes(), out)

	out, mediaType, err = encode(img, "png", limit-1)
	require.NoError(t, err)
	require.Equal(t, "image/jpeg", mediaType)
	decoded, format, err := image.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, "jpeg", format)
	r, g, b, _ := decoded.At(2, 2).RGBA()
	require.Greater(t, min(r, g, b), uint32(0xF000), "transparency becomes white, not black")
}
