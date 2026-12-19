//go:build !windows

package lock_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const (
	helperEnv     = "ANVIL_LOCK_TEST_HELPER"
	helperPathEnv = "ANVIL_LOCK_TEST_PATH"
	helperFDEnv   = "ANVIL_LOCK_TEST_FD"
)

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "pass":
		passAndExec()
	case "adopt":
		adoptAndWait()
	}
	os.Exit(m.Run())
}

func passAndExec() {
	path := os.Getenv(helperPathEnv)
	held, err := lock.TryHold(path)
	if err != nil {
		fmt.Println("hold:", err)
		os.Exit(1)
	}
	fd, err := held.Pass()
	if err != nil {
		fmt.Println("pass:", err)
		os.Exit(1)
	}
	held.Release()
	if _, err := lock.TryFile(path); !errors.Is(err, lock.ErrContended) {
		fmt.Println("releasing a passed lock dropped it")
		os.Exit(1)
	}
	env := []string{helperEnv + "=adopt", helperPathEnv + "=" + path, helperFDEnv + "=" + strconv.Itoa(int(fd))}
	err = syscall.Exec(os.Args[0], os.Args, env)
	fmt.Println("exec:", err)
	os.Exit(1)
}

func adoptAndWait() {
	fd, _ := strconv.Atoi(os.Getenv(helperFDEnv))
	held, err := lock.Adopt(uintptr(fd), os.Getenv(helperPathEnv))
	if err != nil {
		fmt.Println("adopt:", err)
		os.Exit(1)
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		fmt.Println("adopted fd isn't close-on-exec")
		os.Exit(1)
	}
	fmt.Println("held")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	held.Release()
	os.Exit(0)
}

func TestPassedLockIsHeldAcrossExec(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "host.lock")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperEnv+"=pass", helperPathEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "held\n", line)
	_, err = lock.TryFile(path)
	require.ErrorIs(t, err, lock.ErrContended, "the exec'd process holds the lock its predecessor passed")

	require.NoError(t, stdin.Close())
	require.NoError(t, cmd.Wait())
	release, err := lock.TryFile(path)
	require.NoError(t, err)
	release()
}

func TestAdoptRefusesADescriptorForAnotherFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held, err := lock.TryHold(filepath.Join(dir, "a.lock"))
	require.NoError(t, err)
	t.Cleanup(held.Release)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.lock"), nil, 0o600))
	fd, err := held.Pass()
	require.NoError(t, err)

	_, err = lock.Adopt(fd, filepath.Join(dir, "b.lock"))
	require.ErrorContains(t, err, "isn't")
}

func TestAdoptRefusesAClosedDescriptor(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "a.lock")
	f, err := os.Create(path)
	require.NoError(t, err)
	fd := f.Fd()
	require.NoError(t, f.Close())

	_, err = lock.Adopt(fd, path)
	require.Error(t, err)
}

func TestAdoptTakesOverAPassedLock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "a.lock")
	passed, err := lock.TryHold(path)
	require.NoError(t, err)
	fd, err := passed.Pass()
	require.NoError(t, err)

	held, err := lock.Adopt(fd, path)
	require.NoError(t, err)
	_, err = lock.TryFile(path)
	require.ErrorIs(t, err, lock.ErrContended)

	held.Release()
	release, err := lock.TryFile(path)
	require.NoError(t, err)
	release()
}

func TestAdoptRefusesADescriptorWithoutTheLock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "a.lock")
	held, err := lock.TryHold(path)
	require.NoError(t, err)
	t.Cleanup(held.Release)
	other, err := os.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })

	_, err = lock.Adopt(other.Fd(), path)
	require.ErrorIs(t, err, lock.ErrContended)
}
