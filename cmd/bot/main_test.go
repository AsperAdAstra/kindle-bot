package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/AsperAdAstra/kindle-bot/internal/transport"
)

// writeFile creates a regular file standing in for a leftover entry.
func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("partial"), 0o644); err != nil {
		t.Fatalf("Cannot create %q: %v", path, err)
	}
}

// TestRemoveStalePartFiles pins the startup sweep. It deletes every .part
// regular file, but must leave a delivered file alone even when its name ends
// in .tmp, keep a directory whose name ends in .part, and treat a missing or
// empty temporary folder as a normal first run instead of an error.
func TestRemoveStalePartFiles(t *testing.T) {
	tests := []struct {
		name string
		// setup populates the data folder before the sweep runs.
		setup func(t *testing.T, dir string)
		// wantTempDir is false when the temporary folder must not exist
		// afterwards, which is the only observable outcome of the missing
		// folder branch.
		wantTempDir bool
		// want lists the entries that must survive, mapped to whether the
		// survivor has to be a directory.
		want map[string]bool
	}{
		{
			name: "mixed entries",
			setup: func(t *testing.T, dir string) {
				tempDir := transport.TempDir(dir)
				if err := os.MkdirAll(filepath.Join(tempDir, "sub.part"), 0o755); err != nil {
					t.Fatalf("Cannot create sub.part directory: %v", err)
				}
				writeFile(t, filepath.Join(tempDir, "a.part"))
				writeFile(t, filepath.Join(tempDir, "b.tmp"))
			},
			wantTempDir: true,
			want:        map[string]bool{"b.tmp": false, "sub.part": true},
		},
		{
			name:        "missing temp folder",
			setup:       func(t *testing.T, dir string) {},
			wantTempDir: false,
		},
		{
			name: "empty temp folder",
			setup: func(t *testing.T, dir string) {
				if err := os.MkdirAll(transport.TempDir(dir), 0o755); err != nil {
					t.Fatalf("Cannot create temporary folder: %v", err)
				}
			},
			wantTempDir: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.setup(t, dir)

			// The sweep reports failures through log.Printf and returns
			// nothing, so the folder content is the observable result; a panic
			// on the missing folder case fails the test by itself.
			removeStalePartFiles(dir)

			tempDir := transport.TempDir(dir)
			entries, err := os.ReadDir(tempDir)
			if !tt.wantTempDir {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("ReadDir(%q) = %v, want fs.ErrNotExist: the sweep must not create the folder", tempDir, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Cannot read %q after the sweep: %v", tempDir, err)
			}

			survivors := make(map[string]os.DirEntry, len(entries))
			for _, entry := range entries {
				survivors[entry.Name()] = entry
			}
			for name := range survivors {
				if _, ok := tt.want[name]; !ok {
					t.Errorf("%q survived the sweep, want it removed", name)
				}
			}
			for name, wantDir := range tt.want {
				entry, ok := survivors[name]
				if !ok {
					t.Errorf("%q was removed by the sweep, want it kept", name)
					continue
				}
				if entry.IsDir() != wantDir {
					t.Errorf("%q is a directory = %v, want %v", name, entry.IsDir(), wantDir)
				}
			}
		})
	}
}

// TestRedactingWriter pins the log redaction. The standard logger writes one
// entry per call, so the token has to be replaced before the line reaches
// stderr: a regression leaks the bot token, the credential that controls the
// bot.
func TestRedactingWriter(t *testing.T) {
	var buf bytes.Buffer
	writer := redactingWriter{out: &buf}

	line := "Get https://api.telegram.org/bot123456789:AAH-foo_bar/getMe: 401\n"
	n, err := writer.Write([]byte(line))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(line) {
		t.Errorf("Write returned %d, want %d", n, len(line))
	}
	want := "Get https://api.telegram.org/bot<TOKEN>/getMe: 401\n"
	if buf.String() != want {
		t.Errorf("redactingWriter wrote %q, want %q", buf.String(), want)
	}
}
