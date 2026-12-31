package main

import (
	"runtime/debug"
	"testing"
)

func TestInstalledVersion(t *testing.T) {
	for _, tc := range []struct {
		name, version, stamp, module, wantVersion, wantCommit string
	}{
		{"stamped", "v0.1.0-dev", "abc1234", "v0.9.0", "v0.1.0-dev", "abc1234"},
		{"checkout", "dev", "unknown", "(devel)", "dev", "unknown"},
		{"install tag", "dev", "unknown", "v0.9.0", "v0.9.0", "unknown"},
		{"install revision", "dev", "unknown", "v0.9.1-0.20261231123456-abcdef012345", "v0.9.1-0.20261231123456-abcdef012345", "abcdef012345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &debug.BuildInfo{}
			info.Main.Version = tc.module
			gotVersion, gotCommit := installedVersion(tc.version, tc.stamp, info)
			if gotVersion != tc.wantVersion || gotCommit != tc.wantCommit {
				t.Fatalf("version=%q commit=%q, want %q %q", gotVersion, gotCommit, tc.wantVersion, tc.wantCommit)
			}
		})
	}
}
