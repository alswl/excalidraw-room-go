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

func exportUsageError(opts ClientOptions) string {
	switch {
	case opts.Stdout && opts.Output != "":
		return "Choose either stdout or a named output file."
	case opts.Format != "excalidraw" && opts.Format != "png" && opts.Format != "svg":
		return "Use --format excalidraw, png, or svg."
	case !opts.Stdout && opts.Output == "" && (opts.Socket == "" || opts.Format != "excalidraw" || opts.Preview):
		return "Provide --output or --stdout for this export."
	}
	return ""
}

func exportLocal(ctx context.Context, io common.Streams, opts ClientOptions) int {
	input, err := dal.ReadCommandJSON[json.RawMessage](ctx, io.In, opts.Input)
	if ctx.Err() != nil {
		return common.WriteLocalError(io.Err, "Drawing input was cancelled.")
	}
	if err != nil {
		return io.Render(common.Response{Code: "INVALID_DRAWING"})
	}
	return saveDrawing(ctx, io, input, opts)
}

func cancelledExport(io common.Streams) int {
	return common.WriteLocalError(io.Err, "Drawing export was cancelled.")
}

func saveDrawing(ctx context.Context, io common.Streams, source json.RawMessage, opts ClientOptions) int {
	if ctx.Err() != nil {
		return cancelledExport(io)
	}
	format, output := opts.Format, opts.Output
	if !opts.Stdout {
		if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) || !exportDirectoryExists(output) {
			return common.WriteLocalError(io.Err, "Choose a new output file in an existing directory.")
		}
	}
	var drawing agentroom.SeedDrawing
	decodeErr := json.Unmarshal(source, &drawing)
	if ctx.Err() != nil {
		return cancelledExport(io)
	}
	if decodeErr != nil || drawing.Elements == nil {
		return io.Render(common.Response{Code: "INVALID_DRAWING"})
	}
	if err := agentroom.CheckDrawingFiles(ctx, drawing); err != nil {
		if ctx.Err() != nil {
			return cancelledExport(io)
		}
		return io.Render(responseError(err))
	}
	bytes := []byte(source)
	var metadata agentroom.ImageResult
	if format != "excalidraw" {
		var err error
		io.Progress("Rendering the drawing.")
		bytes, metadata, err = agentroom.Render(ctx, drawing, format)
		if ctx.Err() != nil {
			return cancelledExport(io)
		}
		if err != nil {
			return io.Render(responseError(err))
		}
	}
	if ctx.Err() != nil {
		return cancelledExport(io)
	}
	if opts.Stdout && !opts.Preview {
		if err := dal.WriteExport(ctx, io.Out, bytes); err != nil {
			if ctx.Err() != nil {
				return cancelledExport(io)
			}
			return common.WriteLocalError(io.Err, "Cannot write the drawing to stdout.")
		}
		return 0
	}
	if !opts.Preview {
		if err := dal.PublishExport(ctx, output, bytes); err != nil {
			if ctx.Err() != nil {
				return cancelledExport(io)
			}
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
		return common.WriteUsageError(io.Err, "Provide --storage-url and --invite to read the stored scene.")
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
