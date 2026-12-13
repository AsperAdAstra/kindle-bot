package main

import (
	"errors"
	"github.com/AsperAdAstra/kindle-bot/internal/app"
	"github.com/AsperAdAstra/kindle-bot/internal/handler"
	"github.com/AsperAdAstra/kindle-bot/internal/transport"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// shutdownGrace bounds the wait for in-flight work. It stays below Docker's
// default 10s stop grace period, otherwise SIGKILL arrives before we can log.
const shutdownGrace = 5 * time.Second

// defaultDataDir is used when DATA_DIR is set but empty, which envconfig
// reports as a present value instead of applying the default.
const defaultDataDir = "./data"

// apiTimeoutGrace is added to TIMEOUT to bound every Telegram API call. The
// getUpdates long-poll blocks for TIMEOUT by design, so the client timeout has
// to sit above it and still cover connection setup; without any timeout a
// stalled getFile call would pin the worker goroutine forever.
const apiTimeoutGrace = 30 * time.Second

// redactingWriter rewrites the bot token before a log line reaches stderr.
// tgbotapi logs its own failures (log.Println on the failed getUpdates request),
// and net/http embeds the request URL - token included - in that error, so the
// interception has to sit at the standard logger every log site shares.
type redactingWriter struct {
	out io.Writer
}

// Write redacts every token segment in the chunk. The log package writes one
// entry per call, so a token never straddles two Write calls.
func (w redactingWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.out, transport.RedactTokenString(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// removeStalePartFiles deletes leftovers from an interrupted run. The download
// cleanup is a defer, so SIGKILL or the second-signal os.Exit leaves partial
// downloads in the temporary subfolder for good. No download can be in flight
// before main runs, so every .part file found here is stale and every one is
// removed; an age guard would keep a leftover from the crash we just restarted
// from. They live in their own folder, so a delivered user file - including one
// literally named "scan.part" - can never match this sweep. The entries are
// read instead of globbed because the folder name comes from DATA_DIR, where a
// "[", "?" or "*" would make a glob pattern fail or match unintended paths.
//
// This assumes DATA_DIR belongs to one process: the sweep deletes every .part
// it finds, including a partial download another process is still writing. Two
// processes sharing DATA_DIR - a manual `go run` next to the container, or an
// overlapping start - would therefore lose the in-flight download, and the
// os.Rename that publishes it would fail with ENOENT and surface as "nothing to
// forward". Keep DATA_DIR per process rather than adding a lock; the container
// is the only writer this supports.
func removeStalePartFiles(dir string) {
	tempDir := transport.TempDir(dir)
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		// First run: DownloadFile creates the folder on the first download.
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		log.Printf("Cannot look for stale temporary files in %q: %s", tempDir, err.Error())
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".part") {
			continue
		}
		path := filepath.Join(tempDir, entry.Name())
		if err := os.Remove(path); err != nil {
			log.Printf("Cannot remove stale temporary file %q: %s", path, err.Error())
			continue
		}
		log.Printf("Removed stale temporary file %q", path)
	}
}

func main() {
	// Installed before anything else: the token can appear in the first API
	// call, including failures tgbotapi logs itself.
	log.SetOutput(redactingWriter{out: os.Stderr})
	// tgbotapi keeps its own private logger - a *log.Logger writing straight to
	// os.Stderr - so log.SetOutput above does not intercept its lines, including
	// the getUpdates failure that embeds the request URL with the token. Point
	// the library at the standard logger so those lines get redacted too.
	if err := tgbotapi.SetLogger(log.Default()); err != nil {
		log.Printf("Cannot route the Telegram library logger through the redacting writer, its lines are not redacted: %s", err.Error())
	}

	Config, err := app.LoadConfig()
	if err != nil {
		log.Fatalf("Invalid configuration: %s. Check the environment variables listed in example.env (BOT_TOKEN, USER_ID, TIMEOUT, MAIL_FROM, MAIL_TO, SMTP_HOST, SMTP_USERNAME, SMTP_PASSWORD)", err.Error())
	}

	// DATA_DIR is assumed to have a single owning process: the sweep below
	// removes every partial download at startup. Do not point two concurrent
	// processes at the same folder, see removeStalePartFiles.
	if Config.DataDir == "" {
		Config.DataDir = defaultDataDir
	}

	if err := os.MkdirAll(Config.DataDir, 0o755); err != nil {
		log.Fatalf("Cannot create data folder %q: %s", Config.DataDir, err.Error())
	}
	removeStalePartFiles(Config.DataDir)

	apiClient := &http.Client{Timeout: time.Duration(Config.Timeout)*time.Second + apiTimeoutGrace}
	Bot, err := tgbotapi.NewBotAPIWithClient(Config.Token, tgbotapi.APIEndpoint, apiClient)
	if err != nil {
		// A wrong or revoked BOT_TOKEN is the most likely first-run failure, so
		// report it instead of panicking; the error is redacted because the
		// failing URL carries the token.
		log.Fatalf("Cannot authenticate with BOT_TOKEN: %s", transport.RedactToken(err))
	}

	Bot.Debug = Config.Debug
	log.Printf("Authorized on account %s", Bot.Self.UserName)
	u := tgbotapi.NewUpdate(0)
	u.Timeout = Config.Timeout
	Handler := handler.NewHandler(Config, Bot)

	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGINT)

	updates := Bot.GetUpdatesChan(u)

	// stop owns the worker lifetime. Waiting for the library's updates channel
	// to close would take a full getUpdates long-poll (Config.Timeout), because
	// Bot.StopReceivingUpdates is only observed between polls.
	stop := make(chan struct{})
	var stopOnce sync.Once
	requestStop := func() { stopOnce.Do(func() { close(stop) }) }

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case update, ok := <-updates:
				if !ok {
					return
				}
				if err := Handler.HandleIncomingMessage(update); err != nil {
					// Redacted: bot send/API errors embed the token in the URL.
					log.Printf("Error: %s", transport.RedactToken(err))
				}
			}
		}
	}()
	log.Println("Bot started. Press Ctrl+C to stop")

	<-c
	log.Println("Shutting down: stopping update receiver and waiting for in-flight work")

	// Keep reading c: a second Ctrl+C/SIGTERM must not be dropped, otherwise a
	// hung download can only be escaped with kill -9.
	go func() {
		<-c
		log.Println("Second signal received: forcing exit, in-flight work is abandoned")
		os.Exit(1)
	}()

	// Closing stop ends the worker after the message it is handling, independent
	// of the library polling loop; StopReceivingUpdates additionally stops that
	// loop from fetching new updates.
	requestStop()
	Bot.StopReceivingUpdates()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		log.Println("Bot stopped")
	case <-time.After(shutdownGrace):
		log.Printf("Shutdown grace period of %s expired with work still in flight: exiting anyway", shutdownGrace)
	}
}
