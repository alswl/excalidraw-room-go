package dal

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
)

var ErrLocalReply = errors.New("no valid reply from the local session")

func ExchangeLocal(ctx context.Context, path string, req common.Request) (json.RawMessage, error) {
	if !PrivateDirectory(filepath.Dir(path)) {
		return nil, errors.New("use a private session socket directory")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("session socket is unavailable")
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, errors.New("cannot connect to the local session")
	}
	defer func() { _ = connection.Close() }()
	defer context.AfterFunc(ctx, func() { _ = connection.Close() })()
	deadline := time.Now().Add(common.CommandTimeout + time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	_ = connection.SetDeadline(deadline)
	if err := json.NewEncoder(connection).Encode(req); err != nil {
		return nil, ErrLocalReply
	}
	if err := connection.(*net.UnixConn).CloseWrite(); err != nil {
		return nil, ErrLocalReply
	}
	var raw json.RawMessage
	if common.ReadJSON(connection, &raw) != nil {
		return nil, ErrLocalReply
	}
	return raw, nil
}
