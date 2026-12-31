package main

import (
	"fmt"
	"regexp"
	"runtime/debug"

	"github.com/alswl/excalidraw-room-go/pkg/version"
)

var pseudoRevision = regexp.MustCompile(`[.-][0-9]{14}-([0-9a-f]{12})(?:\+incompatible)?$`)
var buildTime = "unknown"

func cliVersion() string {
	release, commit := versionFields()
	return fmt.Sprintf("excalidraw-cli %s (%s)", release, commit)
}

func versionFields() (string, string) {
	info, _ := debug.ReadBuildInfo()
	return installedVersion(version.Version, version.Commit, info)
}

func installedVersion(release, commit string, info *debug.BuildInfo) (string, string) {
	if release != "dev" || info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return release, commit
	}
	release = info.Main.Version
	if commit == "unknown" {
		if match := pseudoRevision.FindStringSubmatch(release); match != nil {
			commit = match[1]
		}
	}
	return release, commit
}
