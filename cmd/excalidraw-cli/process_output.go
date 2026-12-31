package main

import (
	"bytes"
	"context"
	"os"
	"time"
)

// processOutput is only used by the CLI process. An inherited descriptor
// can block in the kernel even after cancellation. Let main exit without
// waiting for that write, without changing the inherited descriptor flags.
type processOutput struct {
	ctx   context.Context
	file  *os.File
	grace time.Duration
}

func (w processOutput) Fd() uintptr { return w.file.Fd() }

func (w processOutput) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil && w.grace == 0 {
		return 0, err
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	// A cancelled Write may return while the syscall still uses the buffer.
	data := bytes.Clone(p)
	go func() {
		n, err := w.file.Write(data)
		done <- result{n, err}
	}()
	select {
	case write := <-done:
		return write.n, write.err
	case <-w.ctx.Done():
	}
	if w.grace > 0 {
		timer := time.NewTimer(w.grace)
		defer timer.Stop()
		select {
		case write := <-done:
			return write.n, write.err
		case <-timer.C:
		}
	}
	return 0, w.ctx.Err()
}
