package app

import (
	"fmt"

	"github.com/AsperAdAstra/kindle-bot/internal/mailer"
	"github.com/kelseyhightower/envconfig"
)

type Config struct {
	Token    string `required:"true" envconfig:"BOT_TOKEN"`
	User     int64  `required:"true" envconfig:"USER_ID"`
	Debug    bool   `default:"false" envconfig:"DEBUG"`
	Timeout  int    `default:"60" envconfig:"TIMEOUT"`
	DataDir  string `default:"./data" envconfig:"DATA_DIR"`
	MailConf mailer.MailConfig
	SMTPConf mailer.SmtpConfig
}

// LoadConfig parses the environment into a Config and reports the problem as an
// error, so the caller can log an actionable message instead of a stack trace.
func LoadConfig() (*Config, error) {
	c := &Config{}
	if err := envconfig.Process("", c); err != nil {
		return nil, err
	}
	// TIMEOUT drives the getUpdates long-poll and the derived API client
	// timeout, so it has to be positive: net/http ignores a non-positive
	// client timeout, which would silently drop that timeout, and a
	// zero long-poll changes the library's behaviour. Reject it here, next to
	// the other required settings, instead of degrading at runtime.
	if c.Timeout <= 0 {
		return nil, fmt.Errorf("TIMEOUT must be a positive number of seconds, got %d", c.Timeout)
	}
	return c, nil
}
