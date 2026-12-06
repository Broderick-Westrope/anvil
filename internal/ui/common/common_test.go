package common

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsImagePath(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"image.png",
		"image.jpg",
		"image.jpeg",
		"dir/IMAGE.PNG",
		"/abs/path/to/photo.Jpeg",
	} {
		require.True(t, IsImagePath(path), "expected %q to be an image path", path)
	}

	for _, path := range []string{
		"file.txt",
		"image.gif",
		"image.png.txt",
		"",
	} {
		require.False(t, IsImagePath(path), "expected %q to not be an image path", path)
	}
}

func TestCount(t *testing.T) {
	t.Parallel()

	require.Equal(t, "1 queued prompt", Count(1, "queued prompt"))
	require.Equal(t, "0 parked items", Count(0, "parked item"))
	require.Equal(t, "3 parked items", Count(3, "parked item"))
}
