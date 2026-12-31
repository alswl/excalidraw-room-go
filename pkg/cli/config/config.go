// Package config loads CLI defaults. Authorization and secrets are excluded.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

var defaults = []string{"socket", "relay", "storage-url", "format", "budget-ms", "decision-ms", "agent-ms"}

func Apply(flags *pflag.FlagSet, file string, explicit bool) error {
	if !explicit {
		file = os.Getenv("EXCALIDRAW_CLI_CONFIG")
		explicit = file != ""
	}
	if !explicit {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(dir) {
			dir, _ = os.UserConfigDir()
		}
		if dir != "" {
			file = filepath.Join(dir, "excalidraw-cli", "config.yaml")
		}
	}

	settings := viper.New()
	settings.AllowEmptyEnv(true)
	if file != "" {
		settings.SetConfigFile(file)
		if err := settings.ReadInConfig(); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
			return errors.New("cannot read CLI config; check the path and file format")
		}
		for _, key := range settings.AllKeys() {
			if !slices.Contains(defaults, key) {
				return errors.New("CLI config contains an unsupported setting; use only the documented defaults")
			}
		}
	}
	for _, key := range defaults {
		flag := flags.Lookup(key)
		if flag == nil || flag.Changed {
			continue
		}
		settings.SetDefault(key, flag.DefValue)
		if err := settings.BindPFlag(key, flag); err != nil {
			return fmt.Errorf("bind CLI flag %s: %w", key, err)
		}
		env := "EXCALIDRAW_CLI_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
		if err := settings.BindEnv(key, env); err != nil {
			return fmt.Errorf("bind CLI default %s: %w", key, err)
		}
		if err := flag.Value.Set(settings.GetString(key)); err != nil {
			return fmt.Errorf("invalid CLI default for --%s", key)
		}
	}
	return nil
}
