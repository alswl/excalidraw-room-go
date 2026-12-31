package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func exportLocal(ctx context.Context, io commandIO, source, format, output string, preview bool) int {
	if output == "" || (format != "excalidraw" && format != "png" && format != "svg") {
		return writeLocalError(io.err, "Provide --output and use the excalidraw, png, or svg format.")
	}
	input, err := readCommandJSON[json.RawMessage](ctx, io.in, source)
	if ctx.Err() != nil {
		return writeLocalError(io.err, "Drawing input was cancelled.")
	}
	if err != nil {
		return writeResponse(io.out, response{Code: "INVALID_DRAWING"})
	}
	return saveDrawing(io, input, format, output, preview)
}

func saveDrawing(io commandIO, source json.RawMessage, format, output string, preview bool) int {
	if format != "excalidraw" && format != "png" && format != "svg" {
		return writeResponse(io.out, response{Code: "INVALID_FORMAT"})
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) || !exportDirectoryExists(output) {
		return writeLocalError(io.err, "Choose a new output file in an existing directory.")
	}
	var drawing agentroom.SeedDrawing
	if json.Unmarshal(source, &drawing) != nil || drawing.Elements == nil {
		return writeResponse(io.out, response{Code: "INVALID_DRAWING"})
	}
	if err := agentroom.CheckDrawingFiles(drawing); err != nil {
		return writeResponse(io.out, responseError(err))
	}
	bytes := []byte(source)
	var metadata agentroom.ImageResult
	if format != "excalidraw" {
		var err error
		bytes, metadata, err = agentroom.Render(drawing, format)
		if err != nil {
			return writeResponse(io.out, responseError(err))
		}
	}
	if !preview {
		if err := privateWrite(output, bytes); err != nil {
			return writeLocalError(io.err, "Cannot write the drawing. Choose a new output file.")
		}
	}
	return writeResponse(io.out, response{Code: "OK", Data: map[string]any{"format": format, "bytes": len(bytes), "render": metadata, "preview": preview}})
}

func exportDirectoryExists(output string) bool {
	info, err := os.Stat(filepath.Dir(output))
	return err == nil && info.IsDir()
}

func storageSnapshot(ctx context.Context, io commandIO, base, source string) int {
	if source == "" || base == "" {
		return writeLocalError(io.err, "Provide --storage-url and --invite to read the stored scene.")
	}
	raw, err := readInvite(ctx, io.in, source)
	if err != nil {
		if ctx.Err() != nil {
			return writeLocalError(io.err, "Invitation input was cancelled.")
		}
		return writeLocalError(io.err, "Read the invitation from stdin or an owner-only regular file.")
	}
	invite, err := agentroom.ParseInvite(raw)
	if err != nil {
		return writeResponse(io.out, responseError(err))
	}
	storage, err := agentroom.NewHTTPStorage(base)
	if err != nil {
		return writeResponse(io.out, responseError(err))
	}
	elements, err := storage.ReadStoredScene(ctx, invite)
	if err != nil {
		return writeResponse(io.out, responseError(err))
	}
	return writeResponse(io.out, response{Code: "OK", Data: map[string]any{"source": "http_storage", "scope": "storage_snapshot", "online_write_ready": false, "elements": elements}})
}
