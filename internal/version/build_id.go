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
// "unknown" when the executable can't be read. It names this process's
// binary even after an install replaces the file, as long as
// PinExecutable ran before the install.
var BuildID = sync.OnceValue(func() string { return pinnedExecutable()() })

var pinnedExecutable = sync.OnceValue(func() func() string {
	path, err := os.Executable()
	if err != nil {
		return func() string { return "unknown" }
	}
	return PinBuildID(path)
})

// PinExecutable opens the running executable now and reads BuildID from
// it in the background, so an install that replaces or deletes the file
// later doesn't change it.
func PinExecutable() {
	pinnedExecutable()
}

// PinBuildID opens the binary at path now and returns a func that reads
// its build ID, read in the background from that open file: a file
// renamed over path or path's removal leaves it unchanged. It is
// "unknown" when path can't be read.
func PinBuildID(path string) func() string {
	f, err := os.Open(path)
	if err != nil {
		return func() string { return "unknown" }
	}
	id := make(chan string, 1)
	go func() {
		defer f.Close()
		sum, err := hashFile(f)
		if err != nil {
			sum = "unknown"
		}
		id <- sum
	}()
	return sync.OnceValue(func() string { return <-id })
}

// FileBuildID returns the build ID of the binary at path as it is on disk
// now, read afresh on every call.
func FileBuildID(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read build ID: %w", err)
	}
	defer f.Close()
	sum, err := hashFile(f)
	if err != nil {
		return "", fmt.Errorf("read build ID of %s: %w", path, err)
	}
	return sum, nil
}

func hashFile(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}
