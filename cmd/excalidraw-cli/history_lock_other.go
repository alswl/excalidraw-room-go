//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package main

import (
	"errors"
	"os"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func acquireHistoryLock(path string) (func(), error) {
	// Preserve the exclusive sentinel on targets without the flock implementation.
	if err := os.Mkdir(path, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, &agentroom.Failure{Code: "HISTORY_BUSY"}
		}
		return nil, err
	}
	return func() { _ = os.Remove(path) }, nil
}
