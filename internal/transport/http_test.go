package transport

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestPartName pins the temporary file name rules: the ".part" suffix the
// startup sweep relies on, a length the filesystem accepts, and no collisions
// between two different long documents.
func TestPartName(t *testing.T) {
	tests := []struct {
		dest string
		want string
	}{
		{dest: "scan.pdf", want: "scan.pdf.part"},
		{dest: "/data/scan.epub", want: "scan.epub.part"},
	}

	for _, tt := range tests {
		if got := partName(tt.dest); got != tt.want {
			t.Errorf("partName(%q) = %q, want %q", tt.dest, got, tt.want)
		}
	}

	// The name limit on most filesystems is 255 bytes.
	name := partName(strings.Repeat("a", 300) + ".pdf")
	if len(name) > 255 {
		t.Errorf("partName of a long name has length %d, want at most 255", len(name))
	}
	if !strings.HasSuffix(name, ".part") {
		t.Errorf("partName of a long name = %q, want a .part suffix", name)
	}

	// Two long names that share the truncated prefix must still differ.
	first := partName(strings.Repeat("a", 300) + "1.pdf")
	second := partName(strings.Repeat("a", 300) + "2.pdf")
	if first == second {
		t.Errorf("partName collides for two long names: %q", first)
	}

	// A long name of multi-byte runes must be cut on a rune boundary: a
	// regression truncates mid-rune and delivers a name that is not UTF-8.
	wide := partName(strings.Repeat("日", 100))
	if len(wide) > 255 {
		t.Errorf("partName of long multi-byte name has length %d, want at most 255", len(wide))
	}
	if !utf8.ValidString(wide) {
		t.Errorf("partName of long multi-byte name is not valid UTF-8: %q", wide)
	}
}

// TestRedactTokenString pins the token redaction: a regression leaks the bot
// token, which is the credential for full control of the bot.
func TestRedactTokenString(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "file url",
			in:   "https://api.telegram.org/file/bot123456789:AAH-foo_bar/getFile?file_id=abc",
			want: "https://api.telegram.org/file/bot<TOKEN>/getFile?file_id=abc",
		},
		{
			name: "api url",
			in:   "Get https://api.telegram.org/bot123456789:AAH-foo_bar/getMe: 401",
			want: "Get https://api.telegram.org/bot<TOKEN>/getMe: 401",
		},
		{
			name: "two tokens",
			in:   "/bot1:abc/x /bot2:def",
			want: "/bot<TOKEN>/x /bot<TOKEN>",
		},
		{
			name: "not a token: plural",
			in:   "https://example.com/bots/getMe",
			want: "https://example.com/bots/getMe",
		},
		{
			name: "not a token: trailing marker",
			in:   "request to https://example.com/bot",
			want: "request to https://example.com/bot",
		},
		{
			name: "not a token: no id digits after the marker",
			// Deliberate: the leading "/bot/" is left alone, but the trailing
			// "/bot123:abc" is a token-shaped segment, so it is redacted. Never
			// leaking a token wins over keeping such a path verbatim.
			in:   "https://example.com/bot/bot123:abc",
			want: "https://example.com/bot/bot<TOKEN>",
		},
		{
			name: "plain prose",
			in:   "nothing to forward",
			want: "nothing to forward",
		},
		{
			name: "already redacted",
			in:   "https://api.telegram.org/bot<TOKEN>/getMe",
			want: "https://api.telegram.org/bot<TOKEN>/getMe",
		},
	}

	for _, tt := range tests {
		got := RedactTokenString(tt.in)
		if got != tt.want {
			t.Errorf("%s: RedactTokenString(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
		if again := RedactTokenString(got); again != got {
			t.Errorf("%s: RedactTokenString is not idempotent: %q became %q", tt.name, got, again)
		}
	}
}

// TestDownloadFile pins the download contract: a successful download is
// published atomically, and a failed one never touches an already delivered
// file and never leaves a partial file behind. A regression here mails an
// error page to Kindle or publishes a half-written document.
func TestDownloadFile(t *testing.T) {
	const body = "document bytes"

	t.Run("success publishes the file", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
		defer server.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "scan.pdf")
		if err := DownloadFile(server.URL+"/file", dest); err != nil {
			t.Fatalf("DownloadFile: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatalf("Cannot read %q: %v", dest, err)
		}
		if string(got) != body {
			t.Errorf("DownloadFile stored %q, want %q", got, body)
		}
		assertNoPartFiles(t, dir)
	})

	t.Run("error status stores nothing", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no such file", http.StatusNotFound)
		}))
		defer server.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "scan.pdf")
		err := DownloadFile(server.URL+"/file", dest)
		if err == nil {
			t.Fatal("DownloadFile of a 404 response = nil, want an error")
		}
		if !strings.Contains(err.Error(), "404") {
			t.Errorf("DownloadFile error = %v, want it to report the status", err)
		}
		if _, statErr := os.Stat(dest); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("The destination exists after a failed download: %v", statErr)
		}
		assertNoPartFiles(t, dir)
	})

	t.Run("truncated body keeps the delivered file", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Announce more than is written: the client sees a truncated body.
			w.Header().Set("Content-Length", "64")
			_, _ = io.WriteString(w, body)
		}))
		defer server.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "scan.pdf")
		if err := os.WriteFile(dest, []byte("delivered"), 0o644); err != nil {
			t.Fatalf("Cannot create %q: %v", dest, err)
		}
		err := DownloadFile(server.URL+"/file", dest)
		if err == nil {
			t.Fatal("DownloadFile of a truncated body = nil, want an error")
		}
		got, readErr := os.ReadFile(dest)
		if readErr != nil {
			t.Fatalf("Cannot read %q: %v", dest, readErr)
		}
		if string(got) != "delivered" {
			t.Errorf("The delivered file changed after a failed download: %q", got)
		}
		assertNoPartFiles(t, dir)
	})

	t.Run("transport failure hides the token", func(t *testing.T) {
		// A listener that is closed right away leaves a port nothing answers
		// on, so the connection is refused instead of hanging.
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("Cannot reserve a port: %v", err)
		}
		addr := listener.Addr().String()
		listener.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "scan.pdf")
		err = DownloadFile("http://"+addr+"/file/bot123456789:AAHsecret/getFile", dest)
		if err == nil {
			t.Fatal("DownloadFile to a refused port = nil, want an error")
		}
		if strings.Contains(err.Error(), "AAHsecret") {
			t.Errorf("The error leaks the bot token: %v", err)
		}
		if _, statErr := os.Stat(dest); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("The destination exists after a failed download: %v", statErr)
		}
		assertNoPartFiles(t, dir)
	})
}

// assertNoPartFiles checks that a finished download left no temporary file
// behind: every failure path has to clean up after itself.
func assertNoPartFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(TempDir(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		t.Fatalf("Cannot read %q: %v", TempDir(dir), err)
	}
	for _, entry := range entries {
		t.Errorf("Leftover file %q in the temporary folder", entry.Name())
	}
}
