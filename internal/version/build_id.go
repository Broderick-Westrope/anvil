package version

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"
)

// BuildID identifies this exact binary: the sha256 of the running
// executable, which unlike Version differs between two dirty builds. It is
// "unknown" when the executable can't be read. It's read once, so it keeps
// naming this process's binary after an install replaces the file.
var BuildID = sync.OnceValue(func() string {
	path, err := os.Executable()
	if err != nil {
		return "unknown"
	}
	id, err := FileBuildID(path)
	if err != nil {
		return "unknown"
	}
	return id
})

// FileBuildID returns the build ID of the binary at path as it is on disk
// now, read afresh on every call.
func FileBuildID(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read build ID: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("read build ID of %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}
