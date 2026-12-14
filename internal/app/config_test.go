package app

import (
	"os"
	"testing"
)

// setRequiredEnv fills in every setting LoadConfig requires, so a test can
// exercise one rule instead of failing on an unrelated setting.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BOT_TOKEN", "test-token")
	t.Setenv("USER_ID", "1")
	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_USERNAME", "test-user")
	t.Setenv("SMTP_PASSWORD", "test-password")
	t.Setenv("MAIL_FROM", "from@example.com")
	t.Setenv("MAIL_TO", "to@example.com")
}

// TestLoadConfigTimeout pins the TIMEOUT rule: a zero or negative value used to
// be accepted and silently degraded the getUpdates long-poll and the derived
// client timeout, so it now has to fail at startup, while leaving TIMEOUT unset
// must keep the 60 second default.
func TestLoadConfigTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout string
		unset   bool
		wantErr bool
	}{
		{name: "zero", timeout: "0", wantErr: true},
		{name: "negative", timeout: "-5", wantErr: true},
		{name: "unset uses default", unset: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			if tt.unset {
				// t.Setenv registers a restore of the original value;
				// unsetting afterwards is what actually exercises the default.
				t.Setenv("TIMEOUT", "")
				os.Unsetenv("TIMEOUT")
			} else {
				t.Setenv("TIMEOUT", tt.timeout)
			}

			c, err := LoadConfig()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("LoadConfig accepted TIMEOUT=%q, want an error", tt.timeout)
				}
				if c != nil {
					t.Errorf("LoadConfig returned a config alongside the error: %+v", c)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig with TIMEOUT unset returned error: %v", err)
			}
			if c.Timeout != 60 {
				t.Errorf("default TIMEOUT = %d, want 60", c.Timeout)
			}
		})
	}
}
