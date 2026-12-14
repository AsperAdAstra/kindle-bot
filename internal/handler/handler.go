package handler

import (
	"errors"
	"fmt"
	"github.com/AsperAdAstra/kindle-bot/internal/app"
	botHelper "github.com/AsperAdAstra/kindle-bot/internal/bot"
	"github.com/AsperAdAstra/kindle-bot/internal/mailer"
	"github.com/AsperAdAstra/kindle-bot/internal/transport"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"log"
	"path/filepath"
)

var (
	errNoMessage    = errors.New("no message")
	errUnauthorized = errors.New("unauthorized")
	errNoAttachment = errors.New("no attachment")
	errNoFile       = errors.New("no file")
	errInvalidName  = errors.New("invalid file name")
)

type Handler struct {
	config *app.Config
	dest   string
	bot    *tgbotapi.BotAPI
}

func NewHandler(config *app.Config, bot *tgbotapi.BotAPI) *Handler {
	return &Handler{
		config: config,
		bot:    bot,
		dest:   config.DataDir,
	}
}

// Handle any received message, filter out
func (h Handler) HandleIncomingMessage(update tgbotapi.Update) error {
	if update.Message == nil { // If there is no message
		return errNoMessage
	}
	// Telegram leaves Message.From nil for a message sent to a chat
	// rather than to a user - a channel post carries SenderChat instead -
	// so the sender is checked before it is dereferenced. A nil
	// dereference here panics in the worker goroutine and takes the whole
	// process down, the very failure the removed log.Fatal used to cause.
	from := update.Message.From
	if from == nil || from.ID != h.config.User { // Ignore anyone except blocked user
		return errUnauthorized
	}

	doc := update.Message.Document
	dest, err := h.downloadFile(doc)
	if err != nil {
		// Log the cause before replying: otherwise a failed delivery is
		// indistinguishable from a message without a document. The message is
		// redacted because Telegram errors embed the bot token in the URL.
		log.Printf("[%s] %s. Cannot download the document (%s). Response: nothing to forward", from.UserName, update.Message.Text, transport.RedactToken(err))
		msg := botHelper.NewMessageReply("nothing to forward", update.Message.Chat.ID, update.Message.MessageID)
		if _, err := h.bot.Send(msg); err != nil {
			return err
		}
		return errNoFile
	}

	// Send email
	mailMsg := mailer.Compose(h.config.MailConf.From, h.config.MailConf.To, doc.FileName, dest)
	if err := mailer.Send(h.config.SMTPConf, mailMsg); err != nil {
		return err
	}

	log.Printf("Email sent to %s", h.config.MailConf.To)
	msg := botHelper.NewMessageReply("sent", update.Message.Chat.ID, update.Message.MessageID)
	if _, err := h.bot.Send(msg); err != nil {
		// Report, do not exit: a failed confirmation must not kill the process
		// from the worker goroutine and skip the shutdown path.
		return err
	}

	return nil
}

// Handle update.Message.Document -> download file do h.dest or return error
func (h Handler) downloadFile(doc *tgbotapi.Document) (string, error) {
	if doc == nil { // If doc is not present in message
		return "", errNoAttachment
	}

	fileUrl, err := h.bot.GetFileDirectURL(doc.FileID)
	if err != nil {
		return "", err
	}

	// Output folder comes from DATA_DIR (default ./data). The document name is
	// chosen by the sender, so anything that is not a plain base name is
	// rejected: a forwarded "../../.ssh/authorized_keys" must not write outside
	// the data folder.
	name, err := safeFileName(doc.FileName)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(h.dest, name)
	if err := transport.DownloadFile(fileUrl, dest); err != nil {
		return "", err
	}

	return dest, nil
}

// safeFileName accepts only a plain file name and rejects anything that
// filepath.Base would change, the "." and ".." entries it leaves intact, and
// the separator itself: filepath.Base("/") is "/", so without that check a
// joined path would collapse onto the data folder and the rename would fail far
// from the cause. The temporary folder name is rejected too: joined to the data
// folder it resolves to that folder, so the download could never be stored, and
// a regular file already carrying the name would break every later download.
func safeFileName(name string) (string, error) {
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return "", fmt.Errorf("%w: %q", errInvalidName, name)
	}
	if name == transport.TempDirName {
		return "", fmt.Errorf("%w: %q is a reserved name", errInvalidName, name)
	}
	if base := filepath.Base(name); name != base {
		return "", fmt.Errorf("%w: %q", errInvalidName, name)
	}
	return name, nil
}
