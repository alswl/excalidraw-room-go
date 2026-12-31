package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

func TestConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("EXCALIDRAW_CLI_CONFIG", "")
	t.Setenv("EXCALIDRAW_CLI_RELAY", "environment")
	t.Setenv("EXCALIDRAW_CLI_FAST_PROVIDER", "must-not-authorize")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "excalidraw-cli"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "excalidraw-cli", "config.yaml"), []byte("socket: file.sock\nrelay: file-relay\n"), 0600))
	for _, tc := range []struct {
		name, expectedRelay, expectedSocket string
		args                                []string
		disableFile                         bool
	}{
		{"flags over env", "flag", "file.sock", []string{"--relay", "flag"}, false},
		{"environment over file", "environment", "file.sock", nil, false},
		{"default with file disabled", "environment", "default.sock", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := pflag.NewFlagSet("serve", pflag.ContinueOnError)
			socket := flags.String("socket", "default.sock", "")
			relay := flags.String("relay", "default-relay", "")
			provider := flags.String("fast-provider", "", "")
			require.NoError(t, flags.Parse(tc.args))
			require.NoError(t, Apply(flags, "", tc.disableFile))
			require.Equal(t, tc.expectedRelay, *relay)
			require.Equal(t, tc.expectedSocket, *socket)
			require.Empty(t, *provider)
			require.False(t, flags.Changed("fast-provider"))
		})
	}
}

func TestConfigRejectsAuthorizationAndSecrets(t *testing.T) {
	for _, key := range []string{"fast-provider", "decision", "decision-preview", "host", "fallback-agent", "openai-api-key"} {
		t.Run(key, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(file, []byte(key+": fixture"), 0600))
			flags := pflag.NewFlagSet("layout", pflag.ContinueOnError)
			require.ErrorContains(t, Apply(flags, file, true), "unsupported setting")
		})
	}
}
