package services

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/dal"
)

func exportLocal(ctx context.Context, io common.Streams, opts ClientOptions) int {
	if !opts.Stdout && opts.Output == "" || (opts.Format != "excalidraw" && opts.Format != "png" && opts.Format != "svg") {
		return common.WriteLocalError(io.Err, "Provide --output or --stdout and use the excalidraw, png, or svg format.")
	}
	input, err := dal.ReadCommandJSON[json.RawMessage](ctx, io.In, opts.Input)
	if ctx.Err() != nil {
		return common.WriteLocalError(io.Err, "Drawing input was cancelled.")
	}
	if err != nil {
		return io.Render(common.Response{Code: "INVALID_DRAWING"})
	}
	return saveDrawing(io, input, opts)
}

func saveDrawing(io common.Streams, source json.RawMessage, opts ClientOptions) int {
	format, output := opts.Format, opts.Output
	if format != "excalidraw" && format != "png" && format != "svg" {
		return io.Render(common.Response{Code: "INVALID_FORMAT"})
	}
	if !opts.Stdout {
		if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) || !exportDirectoryExists(output) {
			return common.WriteLocalError(io.Err, "Choose a new output file in an existing directory.")
		}
	}
	var drawing agentroom.SeedDrawing
	if json.Unmarshal(source, &drawing) != nil || drawing.Elements == nil {
		return io.Render(common.Response{Code: "INVALID_DRAWING"})
	}
	if err := agentroom.CheckDrawingFiles(drawing); err != nil {
		return io.Render(responseError(err))
	}
	bytes := []byte(source)
	var metadata agentroom.ImageResult
	if format != "excalidraw" {
		var err error
		bytes, metadata, err = agentroom.Render(drawing, format)
		if err != nil {
			return io.Render(responseError(err))
		}
	}
	if opts.Stdout && !opts.Preview {
		if _, err := io.Out.Write(bytes); err != nil {
			return common.WriteLocalError(io.Err, "Cannot write the drawing to stdout.")
		}
		return 0
	}
	if !opts.Preview {
		if err := dal.PrivateWrite(output, bytes); err != nil {
			return common.WriteLocalError(io.Err, "Cannot write the drawing. Choose a new output file.")
		}
	}
	return io.Render(common.Response{Code: "OK", Data: map[string]any{"format": format, "bytes": len(bytes), "render": metadata, "preview": opts.Preview}})
}

func exportDirectoryExists(output string) bool {
	info, err := os.Stat(filepath.Dir(output))
	return err == nil && info.IsDir()
}

func StorageSnapshot(ctx context.Context, io common.Streams, base, source string) int {
	if source == "" || base == "" {
		return common.WriteLocalError(io.Err, "Provide --storage-url and --invite to read the stored scene.")
	}
	raw, err := dal.ReadInvite(ctx, io.In, source)
	if err != nil {
		if ctx.Err() != nil {
			return common.WriteLocalError(io.Err, "Invitation input was cancelled.")
		}
		return common.WriteLocalError(io.Err, "Read the invitation from stdin or an owner-only regular file.")
	}
	invite, err := agentroom.ParseInvite(raw)
	if err != nil {
		return io.Render(responseError(err))
	}
	storage, err := agentroom.NewHTTPStorage(base)
	if err != nil {
		return io.Render(responseError(err))
	}
	elements, err := storage.ReadStoredScene(ctx, invite)
	if err != nil {
		return io.Render(responseError(err))
	}
	return io.Render(common.Response{Code: "OK", Data: map[string]any{"source": "http_storage", "scope": "storage_snapshot", "online_write_ready": false, "elements": elements}})
}
