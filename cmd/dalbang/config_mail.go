package main

import (
	"fmt"
	"strconv"

	"gosuda.org/dalbang/internal/out/noticemail"
)

// mailRelay is the SMTP submission relay that sends notification email,
// the last rung of an escalation; without a host the server sends none. The
// config never holds the password: password_env names the variable that
// does.
type mailRelay struct {
	Host string `toml:"host"`
	// Port is the relay's port; 0 takes the TLS mode's default, 465 or 587.
	Port int `toml:"port"`
	// TLS is implicit, the default (RFC 8314), or starttls.
	TLS         noticemail.TLSMode `toml:"tls"`
	Username    string             `toml:"username"`
	PasswordEnv string             `toml:"password_env"`
	From        string             `toml:"from"`
	// mailer is what resolve built, nil without a host.
	mailer *noticemail.Mailer
}

// settings lists the mail keys that an environment variable may set.
func (m *mailRelay) settings() []setting {
	return []setting{
		textSetting("mail.host", &m.Host),
		{"mail.port", func(v string) error {
			port, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("mail.port (%s) must be a port number", envName("mail.port"))
			}
			m.Port = port

			return nil
		}},
		{"mail.tls", func(v string) error { m.TLS = noticemail.TLSMode(v); return nil }},
		textSetting("mail.username", &m.Username),
		textSetting("mail.password_env", &m.PasswordEnv),
		textSetting("mail.from", &m.From),
	}
}

// resolve builds the relay's mailer, reading the password from the
// variable password_env names. Its errors never quote the password.
func (m *mailRelay) resolve(lookupEnv func(string) (string, bool)) error {
	if m.Host == "" {
		if *m != (mailRelay{}) {
			return fmt.Errorf("mail sets a relay without its host: set mail.host (%s)", envName("mail.host"))
		}

		return nil
	}

	var password string

	if m.PasswordEnv != "" {
		value, ok := lookupEnv(m.PasswordEnv)
		if !ok || value == "" {
			return fmt.Errorf("mail.password_env names %s, which is not set; set it to the relay's password", m.PasswordEnv)
		}

		password = value
	}

	if m.TLS == "" {
		m.TLS = noticemail.ImplicitTLS
	}

	mailer, err := noticemail.New(noticemail.Config{Host: m.Host, Port: m.Port, TLS: m.TLS, Username: m.Username, Password: password, From: m.From})
	if err != nil {
		return err
	}

	m.mailer = mailer

	return nil
}
