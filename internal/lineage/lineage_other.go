//go:build !darwin && !linux

package lineage

import "errors"

func stat(int) (string, int, bool, error) {
	return "", 0, false, errors.New("process lineage isn't supported on this platform")
}
