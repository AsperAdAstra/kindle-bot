package transport

import (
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
