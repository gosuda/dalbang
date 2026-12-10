package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// relay is a [mail] section whose password comes from SMTP_PASSWORD.
const relay = "[mail]\nhost = \"smtp.example.com\"\ntls = \"starttls\"\nusername = \"dalbang\"\n" +
	"password_env = \"SMTP_PASSWORD\"\nfrom = \"dalbang@example.com\"\n"

func loadWith(t *testing.T, file string, env map[string]string) (config, error) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dalbang.toml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}

	return loadConfig(path, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
}

// TestConfig_mail: a [mail] relay with a host builds the mailer from the
// password its variable holds, the environment overrides the file, and no
// [mail] sends no email.
func TestConfig_mail(t *testing.T) {
	c, err := loadWith(t, relay, map[string]string{"SMTP_PASSWORD": rand.Text(), "DALBANG_MAIL_PORT": "2587"})
	if err != nil || c.Mail.mailer == nil || c.Mail.Port != 2587 {
		t.Fatalf("a full relay: %+v, %v; want a mailer on port 2587", c.Mail, err)
	}

	if n, err := c.notices(); err != nil || n.Mailer == nil {
		t.Errorf("notices %+v (%v), want the relay's mailer", n, err)
	}

	c, err = loadWith(t, "", nil)
	if n, _ := c.notices(); err != nil || n.Mailer != nil || n.Pusher != nil {
		t.Errorf("no [mail] on loopback: notices %+v (%v), want neither email nor push", n, err)
	}
}

// TestConfig_mailRefusals: a relay the server cannot use is refused with an
// error that names what to fix and never quotes the password.
func TestConfig_mailRefusals(t *testing.T) {
	password := rand.Text()

	for name, tc := range map[string]struct {
		file string
		env  map[string]string
		want string
	}{
		"password unset":  {relay, nil, "SMTP_PASSWORD"},
		"no host":         {"[mail]\nfrom = \"dalbang@example.com\"\n", nil, "mail.host"},
		"plain transport": {strings.Replace(relay, "starttls", "none", 1), map[string]string{"SMTP_PASSWORD": password}, "tls"},
		"bad port":        {relay, map[string]string{"SMTP_PASSWORD": password, "DALBANG_MAIL_PORT": "smtp"}, "mail.port"},
	} {
		_, err := loadWith(t, tc.file, tc.env)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), password) {
			t.Errorf("%s: %v, want an error that names %s and not the password", name, err, tc.want)
		}
	}
}

// TestConfig_pushNeedsAnHTTPSOrigin: Web Push is on exactly when the
// public origin is https.
func TestConfig_pushNeedsAnHTTPSOrigin(t *testing.T) {
	for origin, push := range map[string]bool{"https://dalbang.example.org": true, "http://dalbang.internal": false} {
		c, err := loadWith(t, "[listen]\nmode = \"proxy\"\npublic_origin = \""+origin+"\"\n", nil)
		if err != nil {
			t.Fatal(err)
		}

		if n, err := c.notices(); err != nil || (n.Pusher != nil) != push || n.Origin != origin {
			t.Errorf("origin %s: notices %+v (%v), want a pusher %t", origin, n, err, push)
		}
	}
}
