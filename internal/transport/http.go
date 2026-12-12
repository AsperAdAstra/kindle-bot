package transport

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// downloadTimeoutDefault caps a whole download attempt. Telegram documents are
// up to 20 MB, so the cap has to tolerate a slow but progressing transfer; it
// only exists so a hung download cannot pin the worker goroutine (and the
// shutdown wait) forever.
const downloadTimeoutDefault = 600 * time.Second

// downloadTimeoutEnv overrides the overall download cap, in seconds.
const downloadTimeoutEnv = "DOWNLOAD_TIMEOUT"

// Stall bounds: these abort a dead connection quickly instead of letting it
// sit until the generous overall cap.
const (
	dialTimeout           = 30 * time.Second
	tlsHandshakeTimeout   = 30 * time.Second
	responseHeaderTimeout = 30 * time.Second
)

// httpClient replaces http.Get: the default client has no timeout at all.
var httpClient = newClient()

// newClient builds a client with a flat overall cap plus tighter stall bounds.
// The cap is deliberately generous (see downloadTimeout) so it only catches a
// hung transfer, while dial, TLS handshake and response-header deadlines fail
// a dead connection fast.
func newClient() *http.Client {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	return &http.Client{Transport: transport, Timeout: downloadTimeout()}
}

// DownloadTimeout exposes the overall download cap so the startup sweep can
// tell a stale temporary file from one the previous run delivered successfully.
func DownloadTimeout() time.Duration {
	return downloadTimeout()
}

// downloadTimeout reads DOWNLOAD_TIMEOUT, falling back to the default so a bad
// value degrades into the old behaviour instead of a zero (never expires) cap.
func downloadTimeout() time.Duration {
	raw := os.Getenv(downloadTimeoutEnv)
	if raw == "" {
		return downloadTimeoutDefault
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		log.Printf("Ignoring invalid %s=%q, using %s", downloadTimeoutEnv, raw, downloadTimeoutDefault)
		return downloadTimeoutDefault
	}
	return time.Duration(seconds) * time.Second
}

// RedactToken renders err for logging without the bot token. net/http wraps
// request failures in *url.Error, whose message embeds the request URL - and
// Telegram URLs carry the token as the "/bot<TOKEN>/" path segment. The rest of
// the message is kept, so a failed call is still diagnosable.
func RedactToken(err error) string {
	if err == nil {
		return ""
	}
	return redactBotSegment(err.Error())
}

// RedactTokenString is RedactToken for plain text, such as a line captured
// from the standard logger.
func RedactTokenString(msg string) string {
	return redactBotSegment(msg)
}

// redactBotSegment rewrites every "/bot<id>:<secret>" segment as
// "/bot<TOKEN>", leaving the surrounding text intact.
func redactBotSegment(msg string) string {
	const marker = "/bot"
	var b strings.Builder
	for i := 0; i < len(msg); {
		j := strings.Index(msg[i:], marker)
		if j < 0 {
			b.WriteString(msg[i:])
			break
		}
		start := i + j + len(marker)
		// A Telegram bot token is "<numeric id>:<secret>", so require a digit:
		// this leaves prose such as "/bots" alone.
		if start >= len(msg) || msg[start] < '0' || msg[start] > '9' {
			b.WriteString(msg[i:start])
			i = start
			continue
		}
		end := start
		for end < len(msg) && isTokenChar(msg[end]) {
			end++
		}
		b.WriteString(msg[i:start])
		b.WriteString("<TOKEN>")
		i = end
	}
	return b.String()
}

// isTokenChar reports whether c can appear in a Telegram bot token, which is
// "<bot id>:<secret>" and never contains '/'. Stopping at the first other byte
// keeps the rest of the message readable.
func isTokenChar(c byte) bool {
	switch {
	case c >= '0' && c <= '9':
		return true
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return true
	case c == '_', c == '-', c == ':':
		return true
	}
	return false
}

// TempDirName is the subfolder of the data folder that holds partial downloads.
// Keeping them out of the delivery namespace is what protects a user file: a
// forwarded document named "scan.part" is delivered as "<data>/scan.part" and
// can never be mistaken for a temporary file by the startup sweep. It is
// exported so the handler can reserve the name: a document delivered as
// "<data>/.tmp" would resolve to this folder itself and could never be stored.
const TempDirName = ".tmp"

// TempDir returns the folder for partial downloads inside dataDir, so callers
// such as the startup sweep agree with DownloadFile on where they live.
func TempDir(dataDir string) string {
	return filepath.Join(dataDir, TempDirName)
}

// maxPartBase caps how much of the destination name is copied into the
// temporary file name, leaving room for the hash tag and the ".part" suffix
// inside the usual 255-byte name limit. A name safeFileName accepts - up to 255
// bytes - must not fail at the temporary file.
const maxPartBase = 255 - len(".part") - 1 - 8

// partName turns a destination name into the name of its partial download. A
// long name is truncated and tagged with a hash of the full name, so two
// different long documents never share one temporary file, and the ".part"
// suffix the startup sweep looks for is always there.
func partName(dest string) string {
	base := filepath.Base(dest)
	if len(base) > maxPartBase {
		n := maxPartBase
		// Do not cut a multi-byte rune in half.
		for n > 0 && base[n]&0xC0 == 0x80 {
			n--
		}
		sum := sha256.Sum256([]byte(base))
		base = base[:n] + "-" + hex.EncodeToString(sum[:4])
	}
	return base + ".part"
}

func DownloadFile(url string, dest string) (err error) {
	// Download into a temporary file and publish it with a rename, so a failed
	// attempt never touches an already delivered dest and never leaves a
	// partial document behind. The temporary file sits in the temporary
	// subfolder rather than next to dest, which keeps it out of the namespace
	// user files are delivered into.
	part := filepath.Join(TempDir(filepath.Dir(dest)), partName(dest))
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		return err
	}
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			if closeErr := out.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
		}
		if err != nil {
			if removeErr := os.Remove(part); removeErr != nil {
				log.Printf("Cannot remove temporary file %q: %s", part, removeErr.Error())
			}
		}
	}()

	resp, err := httpClient.Get(url)
	if err != nil {
		// net/http wraps transport failures in *url.Error, whose message embeds
		// the request URL - and the Telegram file URL carries the bot token
		// (https://api.telegram.org/file/bot<TOKEN>/...). Keep only the cause.
		var urlErr *neturl.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			err = urlErr.Err
		}
		return fmt.Errorf("download into %q: %w", dest, err)
	}
	defer resp.Body.Close()

	// http.Get only fails on transport errors: an error page with a 4xx/5xx
	// status would otherwise be saved and mailed to Kindle as the document.
	if resp.StatusCode != http.StatusOK {
		// Report the local target, never the URL: it embeds the bot token.
		return fmt.Errorf("download into %q: unexpected status %s", dest, resp.Status)
	}

	if _, err := io.Copy(out, resp.Body); err != nil {
		return err
	}

	// Close before renaming so a buffered write error fails the download.
	if err := out.Close(); err != nil {
		return err
	}
	closed = true

	if err := os.Rename(part, dest); err != nil {
		return err
	}

	return nil
}
