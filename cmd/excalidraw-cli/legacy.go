package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

type legacyReadOptions struct {
	endpoint, inviteFile, storage string
	timeout                       time.Duration
	updates                       int
	stored                        bool
}

func readLegacy(options legacyReadOptions) (response, error) {
	observation, result, err := options.observe()
	if err != nil {
		return result, err
	}
	elements, err := observation.Document.Elements()
	if err != nil {
		return result, err
	}
	result["code"] = "OK"
	result["document"] = observation.Document
	result["tokens"] = agentroom.Tokens(elements)
	return result, nil
}

func getLegacyElement(options legacyReadOptions, id string, includeDeleted bool) (response, error) {
	observation, result, err := options.observe()
	if err != nil {
		return result, err
	}
	match, err := observation.InspectID(id, includeDeleted)
	if err != nil {
		return result, err
	}
	result["code"] = "OK"
	result["match"] = match
	return result, nil
}

func (options legacyReadOptions) observe() (agentroom.LegacyObservation, response, error) {
	if options.timeout == 0 {
		options.timeout = 5 * time.Second
	}
	var observation agentroom.LegacyObservation
	var err error
	if options.stored {
		observation, err = agentroom.ReadLegacyStoredScene(options.inviteFile, options.storage, options.timeout)
	} else {
		observation, err = agentroom.ReadLegacy(options.endpoint, options.inviteFile, options.timeout, options.updates)
	}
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
		return observation, result, err
	}
	result["asset_state"] = observation.AssetState
	if len(observation.Missing) != 0 {
		result["missing_file_ids"] = observation.Missing
	}
	if len(observation.MissingRefs) != 0 {
		result["images_without_file_id"] = observation.MissingRefs
	}
	return observation, result, nil
}

func getLegacyAsset(options legacyReadOptions, id, output string) (response, error) {
	result := response{"profile": "legacy", "id": id}
	var data []byte
	var mime string
	var err error
	if options.stored {
		if options.timeout == 0 {
			options.timeout = 5 * time.Second
		}
		var stored agentroom.LegacyStoredAsset
		stored, err = agentroom.ReadLegacyStoredAsset(options.inviteFile, options.storage, id, options.timeout)
		data, mime = stored.Data, stored.MIME
		result["observation_scope"] = stored.Observation.Scope
		result["source"] = agentroom.LegacyStorageSource
		result["state"] = stored.Observation.State
		result["scene_authenticated"] = stored.Observation.Source == agentroom.LegacyStorageSource
		if stored.AssetState != "" {
			result["asset_state"] = stored.AssetState
		}
	} else {
		data, mime, err = agentroom.ReadLegacyAsset(options.endpoint, options.inviteFile, options.storage, id)
	}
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

func exportLegacy(options legacyReadOptions, output string) (response, error) {
	result := response{"profile": "legacy", "observation_scope": "peer_observation", "format": "excalidraw"}
	if options.stored {
		result["observation_scope"] = agentroom.LegacyStorageScope
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			result["output_state"] = "occupied"
			return result, &agentroom.Failure{Code: "CONFLICT"}
		}
		return result, err
	}
	if options.timeout == 0 {
		options.timeout = 5 * time.Second
	}
	var archive agentroom.LegacyArchive
	var err error
	if options.stored {
		archive, err = agentroom.ArchiveLegacyStorage(options.inviteFile, options.storage, options.timeout)
		if archive.Source != "" {
			result["source"] = archive.Source
		}
		if archive.State != "" {
			result["state"] = archive.State
		}
	} else {
		archive, err = agentroom.ArchiveLegacy(options.endpoint, options.inviteFile, options.storage, options.timeout)
	}
	if archive.Room != "" {
		result["room"] = archive.Room
	}
	if archive.ElementDigest != "" {
		result["element_sha256"] = archive.ElementDigest
	}
	if archive.RecheckedDigest != "" {
		result["rechecked_element_sha256"] = archive.RecheckedDigest
		if archive.ElementDigest != archive.RecheckedDigest {
			result["archive_state"] = "scene_changed"
		}
	}
	if err != nil {
		return result, err
	}
	if err := writeNewArtifact(output, archive.Data); err != nil {
		if errors.Is(err, os.ErrExist) {
			result["output_state"] = "occupied"
			return result, &agentroom.Failure{Code: "CONFLICT"}
		}
		return result, err
	}
	result["code"] = "OK"
	result["source"] = archive.Source
	result["files"] = archive.Files
	result["bytes"] = len(archive.Data)
	result["sha256"] = agentroom.AssetID(archive.Data)
	return result, nil
}

func applyLegacy(endpoint, inviteFile, storage, input, attemptDir string, timeout time.Duration, dryRun bool) (response, error) {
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
		root, err := openLegacyAttemptDir(attemptDir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		reserve = func(room string) error {
			return writeLegacyAttempt(root, "legacy-attempt-", room, batch.ID, nil)
		}
	}
	if timeout == 0 {
		timeout = 5 * time.Second
		if !dryRun {
			timeout = 25 * time.Second
		}
	}
	result := response{"request_id": batch.ID, "profile": "legacy", "observation_scope": "peer_observation"}
	applied, err := agentroom.ApplyLegacy(endpoint, inviteFile, storage, batch, timeout, reserve)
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

func addLegacyAsset(endpoint, inviteFile, storage, request, input, attemptDir string) (response, error) {
	result := response{"profile": "legacy", "request_id": request}
	data, err := readInputLimit(input, agentroom.LegacyAssetInputMax)
	if err != nil {
		return result, err
	}
	root, err := openLegacyAttemptDir(attemptDir)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	reserve := func(room string, asset agentroom.LegacyUploadAsset) error {
		record, err := json.Marshal(struct {
			Origin string `json:"storage_origin"`
			agentroom.LegacyUploadAsset
		}{storage, asset})
		if err != nil {
			return err
		}
		return writeLegacyAttempt(root, "legacy-upload-", room, request, record)
	}
	uploaded, err := agentroom.UploadLegacyAsset(endpoint, inviteFile, storage, request, data, reserve)
	if uploaded.Room != "" {
		result["room"] = uploaded.Room
	}
	result["attempted"] = uploaded.Attempted
	if err != nil {
		return result, err
	}
	result["code"] = "VERIFIED"
	result["storage_state"] = "verified"
	result["id"] = uploaded.Asset.ID
	result["mime_type"] = uploaded.Asset.MIME
	result["bytes"] = uploaded.Asset.Size
	result["sha256"] = uploaded.Asset.Digest
	return result, nil
}

func openLegacyAttemptDir(path string) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		_ = root.Close()
		return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	return root, nil
}

// A claim is intentionally retained after a lost or rejected observation.
func writeLegacyAttempt(root *os.Root, prefix, room, id string, payload []byte) error {
	name := prefix + agentroom.AssetID([]byte(room+"/"+id))
	marker, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	if err != nil {
		return err
	}
	_, writeErr := marker.Write(payload)
	if err := errors.Join(writeErr, marker.Sync(), marker.Close()); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
