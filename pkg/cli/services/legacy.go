package services

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
)

func (s *service) draw(ctx context.Context, req common.Request) common.Response {
	var drawing agentroom.Drawing
	if json.Unmarshal(req.Input, &drawing) != nil {
		return common.Response{Code: "INVALID_INPUT"}
	}
	snapshot, err := s.session.Snapshot(ctx)
	if err != nil {
		return responseError(err)
	}
	draft, err := drawing.Draft(snapshot)
	if err != nil {
		if agentroom.Code(err) == "CONFLICT" {
			var conflicts []string
			current := snapshot.Tokens()
			for key, expected := range drawing.Depends {
				if current[key] != expected {
					conflicts = append(conflicts, key)
				}
			}
			slices.Sort(conflicts)
			return common.Response{Code: "CONFLICT", Data: map[string]any{"operation_id": drawing.Operation, "conflict_ids": conflicts}}
		}
		return responseError(err)
	}
	data, err := json.Marshal(draft)
	if err != nil {
		return responseError(err)
	}
	return s.handle(ctx, common.Request{Command: "preview", Input: data})
}
