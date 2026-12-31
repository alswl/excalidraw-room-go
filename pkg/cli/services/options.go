package services

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
)

type ClientOptions struct {
	Socket, Input, Format, Output       string
	After                               uint64
	Payload, AllowLast, Preview, Stdout bool
	Selection                           common.SelectionFlags
}

type ServeOptions struct {
	Socket, Relay, Invite, InviteOut, Seed, StorageURL, FastProvider string
	Create                                                           bool
}
