package main

import (
	"context"
	"encoding/json"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const watchOutputGrace = 200 * time.Millisecond

type cliOutput struct {
	encoder *json.Encoder
	ctx     context.Context
	stop    context.CancelFunc
	pending <-chan error
}

func (o *cliOutput) startWatch() context.Context {
	o.ctx, o.stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return o.ctx
}

func (o *cliOutput) close() {
	if o.stop != nil {
		o.stop()
	}
}

// Write at most one record at a time. stdout can be an inherited blocking
// pipe. Cancellation must let the caller unwind even while Encode is blocked.
func (o *cliOutput) write(record any) <-chan error {
	done := make(chan error, 1)
	go func() { done <- o.encoder.Encode(record) }()
	return done
}

func (o *cliOutput) event(record any) error {
	if err := o.ctx.Err(); err != nil {
		return err
	}
	done := o.write(record)
	select {
	case err := <-done:
		return err
	case <-o.ctx.Done():
		o.pending = done
		return o.ctx.Err()
	}
}

func (o *cliOutput) finish(record any) error {
	if o.ctx == nil {
		return o.encoder.Encode(record)
	}
	if o.pending == nil {
		done := o.write(record)
		select {
		case err := <-done:
			return err
		case <-o.ctx.Done():
			return drainWatchOutput(done, nil)
		}
	}
	return drainWatchOutput(o.pending, func() <-chan error { return o.write(record) })
}

// Give a consuming reader time to receive the terminal record. If the pipe
// stays blocked, process exit releases the single outstanding writer.
func drainWatchOutput(done <-chan error, terminal func() <-chan error) error {
	timer := time.NewTimer(watchOutputGrace)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case err := <-done:
		if err != nil || terminal == nil {
			return err
		}
	}
	select {
	case <-timer.C:
		return nil
	case err := <-terminal():
		return err
	}
}
