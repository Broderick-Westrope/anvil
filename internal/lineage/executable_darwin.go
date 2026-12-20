//go:build darwin && cgo

package lineage

/*
#include <libproc.h>
*/
import "C"

import (
	"errors"
	"unsafe"
)

func executable(pid int) (string, error) {
	var buf [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	n, err := C.proc_pidpath(C.int(pid), unsafe.Pointer(&buf[0]), C.uint32_t(len(buf)))
	if n <= 0 {
		return "", errors.Join(errors.New("proc_pidpath failed"), err)
	}
	return C.GoStringN(&buf[0], n), nil
}
