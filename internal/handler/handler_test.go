package handler

import (
	"errors"
	"testing"
)

// TestSafeFileName pins the name guard: the document name is chosen by the
// sender, so a regression here re-opens writing outside DATA_DIR.
func TestSafeFileName(t *testing.T) {
	tests := []struct {
		name    string
		want    string
		wantErr bool
	}{
		{name: "", wantErr: true},
		{name: ".", wantErr: true},
		{name: "..", wantErr: true},
		{name: "/", wantErr: true},
		{name: "a/b", wantErr: true},
		{name: "../x", wantErr: true},
		{name: "/etc/passwd", wantErr: true},
		{name: "./x", wantErr: true},
		{name: ".tmp", wantErr: true}, // reserved temporary folder name
		{name: "scan.pdf", want: "scan.pdf"},
		{name: "scan.part", want: "scan.part"},
		{name: ".hidden", want: ".hidden"},
		{name: "a b.epub", want: "a b.epub"},
	}

	for _, tt := range tests {
		got, err := safeFileName(tt.name)
		if tt.wantErr {
			if err == nil {
				t.Errorf("safeFileName(%q) = %q, want an error", tt.name, got)
				continue
			}
			if !errors.Is(err, errInvalidName) {
				t.Errorf("safeFileName(%q) error = %v, want %v", tt.name, err, errInvalidName)
			}
			continue
		}
		if err != nil {
			t.Errorf("safeFileName(%q) unexpected error: %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("safeFileName(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}
