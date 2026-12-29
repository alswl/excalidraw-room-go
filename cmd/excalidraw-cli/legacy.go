package main

import (
	"bytes"
	"errors"
	"os"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func readLegacy(endpoint, inviteFile string, timeout time.Duration, updates int) (response, error) {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	observation, err := agentroom.ReadLegacy(endpoint, inviteFile, timeout, updates)
	result := response{
		"profile": observation.Profile, "state": observation.State, "observation_scope": observation.Scope,
		"observed_updates": observation.Updates, "buffered_updates": observation.Buffered,
	}
	if observation.First {
		result["first_in_room"] = true
	}
	if observation.Room != "" {
		result["room"] = observation.Room
	}
	if observation.Source != "" {
		result["source"] = observation.Source
	}
	if err != nil {
		return result, err
	}
	result["code"] = "OK"
	elements, err := observation.Document.Elements()
	if err != nil {
		return result, err
	}
	result["document"] = observation.Document
	result["tokens"] = agentroom.Tokens(elements)
	result["asset_state"] = observation.AssetState
	if len(observation.Missing) != 0 {
		result["missing_file_ids"] = observation.Missing
	}
	if len(observation.MissingRefs) != 0 {
		result["images_without_file_id"] = observation.MissingRefs
	}
	return result, nil
}

func getLegacyAsset(endpoint, inviteFile, storage, id, output string) (response, error) {
	data, mime, err := agentroom.ReadLegacyAsset(endpoint, inviteFile, storage, id)
	result := response{"profile": "legacy", "id": id}
	if err != nil {
		return result, err
	}
	if err := writeNewArtifact(output, data); err != nil {
		return result, err
	}
	result["code"] = "OK"
	result["mime_type"] = mime
	result["bytes"] = len(data)
	result["sha256"] = agentroom.AssetID(data)
	return result, nil
}

func applyLegacy(endpoint, inviteFile, input, attemptDir string, timeout time.Duration, dryRun bool) (response, error) {
	data, err := readInput(input)
	if err != nil {
		return nil, err
	}
	var batch agentroom.Batch
	if agentroom.Decode(bytes.NewReader(data), &batch) != nil {
		return invalid()
	}
	var reserve func(string) error
	if !dryRun {
		root, err := os.OpenRoot(attemptDir)
		if err != nil {
			return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
		}
		defer func() { _ = root.Close() }()
		info, err := root.Stat(".")
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
		}
		reserve = func(room string) error {
			return markLegacyAttempt(root, room, batch.ID)
		}
	}
	if timeout == 0 {
		timeout = 5 * time.Second
		if !dryRun {
			timeout = 25 * time.Second
		}
	}
	result := response{"request_id": batch.ID, "profile": "legacy", "observation_scope": "peer_observation"}
	applied, err := agentroom.ApplyLegacy(endpoint, inviteFile, batch, timeout, reserve)
	if applied.Room != "" {
		result["room"] = applied.Room
	}
	if applied.Peer != "" {
		result["roster_peer"] = applied.Peer
	}
	if !dryRun {
		result["attempted"] = applied.Attempted
	}
	if err != nil {
		return result, err
	}
	result["change"] = applied.Change
	if dryRun {
		result["code"] = "PREVIEW"
	} else {
		result["code"] = "OBSERVED"
	}
	return result, nil
}

// A claim is intentionally retained after a lost or rejected observation.
func markLegacyAttempt(root *os.Root, room, id string) error {
	name := "legacy-attempt-" + agentroom.AssetID([]byte(room+"/"+id))
	marker, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	if err != nil {
		return err
	}
	if err := errors.Join(marker.Sync(), marker.Close()); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
