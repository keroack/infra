//go:build linux || darwin

package sccache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Native gap: sccache has no entry/drain protocol. BSD flock supplies per-open-description
// shared leases, including between goroutines; process-scoped fcntl remains the server lease.
func regular(path string, create bool) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Open(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		_ = file.Close()
		return nil, fmt.Errorf("sccache requires regular authority file %q", path)
	}
	return file, nil
}

func identity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

func fileIdentity(path string, mode os.FileMode) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Type() != mode {
		return "", fmt.Errorf("unexpected sccache file type at %q", path)
	}
	return identity(info), nil
}

func lockFile(ctx context.Context, path string, create, exclusive bool) (*os.File, error) {
	file, err := regular(path, create)
	if err != nil {
		return nil, err
	}
	operation := unix.LOCK_SH | unix.LOCK_NB
	if exclusive {
		operation = unix.LOCK_EX | unix.LOCK_NB
	}
	err = until(ctx, func() (bool, error) {
		err := unix.Flock(int(file.Fd()), operation)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
			return false, nil
		}
		return err == nil, err
	})
	if err == nil {
		held, _ := file.Stat()
		current, check := fileIdentity(path, 0)
		if check != nil || current != identity(held) {
			err = fmt.Errorf("sccache authority file replaced: %q", path)
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("sccache lock %s: %w", path, err)
	}
	return file, nil
}

func leaseEvidence(path string) (string, bool, error) {
	file, err := regular(path, false)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock); err != nil {
		return "", false, err
	}
	return identity(info), lock.Type == unix.F_WRLCK && lock.Start == 0 && lock.Len == 0, nil
}
