package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeExportDashOutput(t *testing.T) {
	a, _, _ := startP1Creator(t, "testdata/native-loop.excalidraw", "")
	drawing, err := os.ReadFile("testdata/native-loop.excalidraw")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dash := filepath.Join(dir, "-")
	run := func(t *testing.T, dir string, input []byte, want int, args ...string) (stdout, stderr []byte) {
		t.Helper()
		cmd := exec.CommandContext(a.ctx, a.binary, append([]string{"export", "--config="}, args...)...)
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(input)
		var diagnostics bytes.Buffer
		cmd.Stderr = &diagnostics
		stdout, err := cmd.Output()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		stderr = diagnostics.Bytes()
		t.Logf("export %v exit %d: stdout=%d bytes stderr=%q", args, code, len(stdout), stderr)
		if code != want {
			t.Fatalf("exit %d, want %d", code, want)
		}
		return stdout, stderr
	}

	for _, tc := range []struct {
		name       string
		input      []byte
		args, flag []string
	}{
		{"local JSON bytes", drawing, []string{"--input", "-", "--json"}, []string{"--output", "-"}},
		{"local PNG bytes", drawing, []string{"--input", "-", "--format", "png"}, []string{"-o", "-"}},
		{"live SVG bytes", nil, []string{"--socket", a.socket, "--format", "svg"}, []string{"--output", "-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			want, _ := run(t, dir, tc.input, 0, append(tc.args, "--stdout")...)
			got, stderr := run(t, dir, tc.input, 0, append(tc.args, tc.flag...)...)
			if _, err := os.Lstat(filepath.Join(dir, "-")); !os.IsNotExist(err) {
				t.Errorf("stdout alias created a file named -: %v", err)
			}
			if len(want) == 0 || !bytes.Equal(got, want) || len(stderr) != 0 {
				t.Fatalf("stdout alias differs from --stdout: got %d bytes, want %d", len(got), len(want))
			}
		})
	}

	preview, stderr := run(t, dir, drawing, 0, "--input", "-", "--output", "-", "--dry-run")
	if !bytes.Contains(preview, []byte(`"preview":true`)) || len(stderr) != 0 {
		t.Fatalf("dry run wrote drawing bytes or diagnostics: stdout=%q stderr=%q", preview, stderr)
	}
	if _, err := os.Lstat(dash); !os.IsNotExist(err) {
		t.Fatal("dry run created a file named -")
	}
	out, stderr := run(t, dir, []byte(`{"elements":null}`), 1, "--input", "-", "-o", "-")
	if len(out) != 0 || !strings.Contains(string(stderr), "INVALID_DRAWING") {
		t.Fatalf("raw stream received error output: stdout=%q stderr=%q", out, stderr)
	}

	run(t, dir, drawing, 0, "--input", "-", "--output", "./-")
	info, err := os.Stat(dash)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("explicit dash file is missing or not private: %v %v", info, err)
	}
	saved, err := os.ReadFile(dash)
	if err != nil {
		t.Fatal(err)
	}
	streamed, _ := run(t, dir, drawing, 0, "--input", "-", "-o", "-")
	if !bytes.Equal(streamed, saved) {
		t.Fatal("an existing literal dash file interfered with stdout")
	}
	both, _ := run(t, dir, drawing, 0, "--input", "-", "--stdout", "--output", "-")
	if !bytes.Equal(both, saved) {
		t.Fatal("equivalent stdout flags selected a different destination")
	}
	run(t, dir, drawing, 2, "--input", "-", "--stdout", "--output", "./-")
	run(t, dir, []byte(`{"elements":[]}`), 1, "--input", "-", "--output", "./-")
	current, err := os.ReadFile(dash)
	if err != nil || !bytes.Equal(current, saved) {
		t.Fatalf("existing output was overwritten: %v", err)
	}
}
