package lineage

import "golang.org/x/sys/unix"

func stat(pid int) (name string, ppid int, hasTTY bool, err error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", 0, false, err
	}
	hasTTY = info.Eproc.Tdev != -1 && info.Eproc.Tdev != 0
	return unix.ByteSliceToString(info.Proc.P_comm[:]), int(info.Eproc.Ppid), hasTTY, nil
}
