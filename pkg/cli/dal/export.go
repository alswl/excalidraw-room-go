package dal

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func WriteExport(ctx context.Context, out io.Writer, payload []byte) error {
	for len(payload) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := payload[:min(len(payload), 64<<10)]
		n, err := out.Write(chunk)
		if err != nil {
			return err
		}
		if n != len(chunk) {
			return io.ErrShortWrite
		}
		payload = payload[n:]
	}
	return ctx.Err()
}

func PublishExport(ctx context.Context, path string, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".drawing-export-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err := WriteExport(ctx, file, payload); err != nil {
		_ = file.Close()
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Publish the completed private file atomically. Link refuses an existing
	// destination, including a file created after the preliminary check.
	return os.Link(name, path)
}
