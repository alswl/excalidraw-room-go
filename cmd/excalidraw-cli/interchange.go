package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func sceneImport(endpoint, invitePath, inputPath string, input agentroom.Import, preview bool) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	data, err := readInput(inputPath)
	if err != nil {
		return nil, err
	}
	input.Source, err = agentroom.ReadImportDocument(data)
	if err != nil {
		return nil, err
	}
	receipt, change, repeated, err := client.Import(invite, input, preview)
	return mutationResult(input.ID, preview, receipt, change, repeated, err)
}

func sceneExport(endpoint, invitePath, output, format string) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	root, doc, err := client.Read(invite)
	if err != nil {
		return nil, err
	}
	if err := doc.ValidateImageResources(); err != nil {
		return nil, err
	}
	result := response{"code": "OK", "revision": root.Revision, "format": format}
	var data []byte
	if format == "excalidraw" {
		data, err = json.Marshal(doc)
		data = append(data, '\n')
	} else {
		var info agentroom.ImageResult
		data, info, err = agentroom.Render(doc, format)
		result["image"] = info
	}
	if err != nil {
		return nil, err
	}
	if err := writeNewArtifact(output, data); err != nil {
		return nil, err
	}
	return result, nil
}

func writeNewArtifact(output string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(output), ".agent-export-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, writeErr := temp.Write(data)
	closeErr := temp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	// Publishing through a hard link keeps an existing output untouched,
	// including a file created concurrently after reading the room.
	return os.Link(temp.Name(), output)
}
