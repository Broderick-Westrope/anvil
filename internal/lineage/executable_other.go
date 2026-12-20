//go:build !(darwin && cgo)

package lineage

import (
	"errors"
	"fmt"
)

func executable(int) (string, error) {
	return "", fmt.Errorf("reading a process's executable: %w", errors.ErrUnsupported)
}
