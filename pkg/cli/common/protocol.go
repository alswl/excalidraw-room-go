package common

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

type Response struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

func ExitCode(code string) int {
	switch code {
	case "OK", "NOOP", "OBSERVED":
		return 0
	case "CONFLICT":
		return 5
	case "UNCONFIRMED":
		return 6
	default:
		return 1
	}
}

func withConflictHint(result Response) Response {
	if result.Code == "CONFLICT" {
		const reread = "Reread the affected elements with inspect or query, then preview again with a new operation ID."
		if result.Message != "" {
			result.Message += " "
		}
		result.Message += reread
	}
	return result
}

func WriteResponse(out io.Writer, result Response) int {
	if err := json.NewEncoder(out).Encode(withConflictHint(result)); err != nil {
		return 1
	}
	return ExitCode(result.Code)
}

func WriteLocalError(out io.Writer, message string) int {
	_, _ = fmt.Fprintln(out, message)
	return 1
}

func WriteUsageError(out io.Writer, message string) int {
	_, _ = fmt.Fprintln(out, message)
	return 2
}

func ReadJSON(in io.Reader, destination any) error {
	data, err := io.ReadAll(io.LimitReader(in, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || json.Unmarshal(data, destination) != nil {
		return errors.New("invalid or oversized JSON")
	}
	return nil
}

const CommandTimeout = 10 * time.Second

type Request struct {
	Command   string          `json:"command"`
	Input     json.RawMessage `json:"input,omitempty"`
	After     uint64          `json:"after,omitempty"`
	AllowLast bool            `json:"allow_last,omitempty"`
	Selection SelectionFlags  `json:"selection,omitempty"`
}

type SelectionFlags struct {
	Mode          string `json:"mode,omitempty"`
	Decision      string `json:"decision,omitempty"`
	Preview       bool   `json:"preview,omitempty"`
	Host          bool   `json:"host,omitempty"`
	FallbackAgent bool   `json:"fallback_agent,omitempty"`
	BudgetMS      int    `json:"budget_ms,omitempty"`
	DecisionMS    int    `json:"decision_ms,omitempty"`
	AgentMS       int    `json:"agent_ms,omitempty"`
}

func ValidDecisionProvider(provider string) bool {
	return provider == "openai" || provider == "typesafe"
}

type Streams struct {
	In             io.Reader
	Out, Err       io.Writer
	Mode           Display
	Quiet, Verbose bool
}

func ExactJSON(data []byte, result any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("extra JSON input")
	}
	return nil
}
