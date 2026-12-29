package main

import (
	"strconv"
	"strings"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func inspectScene(endpoint, invitePath, id, rawRegion string, includeDeleted bool) (response, error) {
	var region *[4]float64
	if rawRegion != "" {
		fields := strings.Split(rawRegion, ",")
		if len(fields) != 4 {
			return invalid()
		}
		region = new([4]float64)
		for i, field := range fields {
			value, err := strconv.ParseFloat(strings.TrimSpace(field), 64)
			if err != nil {
				return invalid()
			}
			region[i] = value
		}
	}
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	root, doc, err := client.Read(invite)
	if err != nil {
		return nil, err
	}
	matches, err := doc.Inspect(id, region, includeDeleted)
	if err != nil {
		return nil, err
	}
	result := response{"code": "OK", "revision": root.Revision}
	if id == "" {
		result["matches"] = matches
	} else {
		result["match"] = matches[0]
	}
	return result, nil
}

func addAsset(endpoint, invitePath, request, input string, preview bool) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	data, err := readInput(input)
	if err != nil {
		return nil, err
	}
	receipt, change, repeated, err := client.AddAsset(invite, request, data, preview)
	result, err := mutationResult(request, preview, receipt, change, repeated, err)
	if err == nil {
		result["file_id"] = agentroom.AssetID(data)
	}
	return result, err
}

func getAsset(endpoint, invitePath, id, output string) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	root, doc, err := client.Read(invite)
	if err != nil {
		return nil, err
	}
	data, err := doc.Asset(id)
	if err != nil {
		return nil, err
	}
	if err := writeNewArtifact(output, data); err != nil {
		return nil, err
	}
	return response{"code": "OK", "id": id, "revision": root.Revision, "bytes": len(data)}, nil
}
