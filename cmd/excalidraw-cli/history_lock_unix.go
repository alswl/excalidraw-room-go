//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package main

import (
	"errors"
	"os"
	"syscall"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func acquireHistoryLock(path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		switch {
		case errors.Is(err, syscall.EISDIR):
			// An older CLI used a directory sentinel and stored no owner identity.
			return nil, &agentroom.Failure{Code: "HISTORY_BUSY"}
		case errors.Is(err, syscall.ELOOP):
			return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
		default:
			return nil, err
		}
	}
	file := os.NewFile(uintptr(fd), path)
	release := func() { _ = file.Close() }
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 {
		release()
		return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		release()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, &agentroom.Failure{Code: "HISTORY_BUSY"}
		}
		return nil, err
	}
	entry, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, entry) || entry.Mode().Perm()&0077 != 0 {
		release()
		return nil, &agentroom.Failure{Code: "CONFLICT"}
	}
	// Keep the inode in place. A second writer must lock this same inode,
	// including after the kernel releases the lock on process exit.
	return release, nil
}
