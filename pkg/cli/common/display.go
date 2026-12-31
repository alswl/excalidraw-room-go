package common

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

type Display string

const (
	JSON  Display = "json"
	Plain Display = "plain"
	Human Display = "human"
)

func (s Streams) Render(result Response) int {
	return s.displayResponse(withConflictHint(result))
}

func (s Streams) RenderWire(raw json.RawMessage) int {
	var result struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.Code == "" {
		return WriteLocalError(s.Err, "The local session returned invalid JSON.")
	}
	if s.Mode == JSON || s.Mode == "" {
		if _, err := fmt.Fprintln(s.Out, string(raw)); err != nil {
			return 1
		}
		return ExitCode(result.Code)
	}
	return s.displayResponse(Response{Code: result.Code, Message: result.Message, Data: result.Data})
}

func (s Streams) displayResponse(result Response) int {
	if s.Mode == JSON || s.Mode == "" {
		if err := json.NewEncoder(s.Out).Encode(result); err != nil {
			return 1
		}
		return ExitCode(result.Code)
	}
	out := s.Out
	code := ExitCode(result.Code)
	if code != 0 {
		out = s.Err
	}
	line := result.Code
	if result.Message != "" {
		if s.Mode == Plain {
			line += "\t" + strings.Join(strings.Fields(result.Message), " ")
		} else {
			line += " — " + result.Message
		}
	}
	if _, err := fmt.Fprintln(out, line); err != nil {
		return 1
	}
	if result.Data == nil {
		return code
	}
	raw, err := json.Marshal(result.Data)
	if err != nil || bytes.Equal(raw, []byte("null")) {
		return code
	}
	if s.Mode == Human {
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, raw, "", "  "); err == nil {
			raw = formatted.Bytes()
		}
	}
	if _, err := fmt.Fprintln(out, string(raw)); err != nil {
		return 1
	}
	return code
}

func (s Streams) Progress(message string) {
	if s.Quiet {
		return
	}
	if s.Verbose {
		slog.New(slog.NewTextHandler(s.Err, nil)).Info(message)
	} else if s.Mode == Human {
		_, _ = io.WriteString(s.Err, message+"\n")
	}
}
