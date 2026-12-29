package main

import (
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
	result["document"] = observation.Document
	result["asset_state"] = observation.AssetState
	if len(observation.Missing) != 0 {
		result["missing_file_ids"] = observation.Missing
	}
	if len(observation.MissingRefs) != 0 {
		result["images_without_file_id"] = observation.MissingRefs
	}
	return result, nil
}
