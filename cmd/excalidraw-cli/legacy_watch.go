package main

import (
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func legacyMembers(endpoint, invite string, timeout time.Duration) (response, error) {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	view, err := agentroom.ReadLegacyMembers(endpoint, invite, timeout)
	result := response{
		"profile": view.Profile, "state": view.State, "roster_state": view.RosterState,
		"scene_authenticated": view.SceneAuthenticated, "observation_scope": view.Scope,
	}
	if view.Room != "" {
		result["room"] = view.Room
	}
	if view.Source != "" {
		result["source"] = view.Source
	}
	if view.Roster != nil {
		result["roster"] = view.Roster
	}
	if err != nil {
		return result, err
	}
	result["code"] = "OK"
	return result, nil
}

func watchLegacyRoom(output *cliOutput, endpoint, invite string, timeout time.Duration, count int) (response, error) {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	ctx := output.startWatch()
	err := agentroom.WatchLegacy(ctx, endpoint, invite, timeout, count, func(event agentroom.LegacyWatchEvent) error {
		return output.event(struct {
			Protocol int `json:"protocol"`
			agentroom.LegacyWatchEvent
		}{agentroom.Protocol, event})
	})
	result := response{"profile": "legacy", "observation_scope": "peer_observation"}
	switch {
	case ctx.Err() != nil:
		result["state"] = "watch_stopped"
	case err != nil:
		return result, err
	default:
		result["state"] = "watch_complete"
	}
	result["code"] = "OK"
	return result, nil
}
