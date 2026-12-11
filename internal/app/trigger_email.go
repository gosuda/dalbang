package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// mailBatch caps the messages one check of a mailbox reads; the rest wait
// for the next check.
const mailBatch = 20

// errNotMailbox refuses a vault item as an email trigger's mailbox: it is
// not the owner's, not a login, or does not list https://<host>.
var errNotMailbox = errors.New("the mailbox item is not a login of the routine's owner that lists the mail server")

// mailMark is what an email trigger keeps of its last check: where it left
// the folder, and whether the check failed.
type mailMark struct {
	port.MailMark
	Failing bool `json:"failing,omitempty"`
}

// mailboxLogin returns the username and password of the vault item s signs
// in with, when it is a login of owner's, saved rather than a Secure Form's,
// whose origins list https://<Host>; otherwise it fails with errNotMailbox.
// A password too short to mask fails with errUnmaskable: a mail server that
// echoed it in a message would hand it to the bot unmasked.
func (k keyring) mailboxLogin(ctx context.Context, tx port.RepoTx, owner port.AccountID, s port.EmailTrigger) (string, port.Secret, error) {
	rec, err := tx.VaultItem(ctx, s.Mailbox)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return "", port.Secret{}, errNotMailbox
	case err != nil:
		return "", port.Secret{}, err
	case rec.Owner != owner || rec.Task != "" || rec.Item.Kind != port.VaultLogin ||
		!slices.Contains(rec.Item.Origins, port.Origin("https://"+s.Host)):
		return "", port.Secret{}, errNotMailbox
	}

	key, err := k.account(ctx, tx, owner)
	if err != nil {
		return "", port.Secret{}, err
	}

	password, err := openForUse(rec.Values, key, port.FieldPassword)

	return rec.Item.Username, password, err
}

// mailLogin returns the username and password of s's mailbox item for the
// owner of r's bot, as mailboxLogin opens them.
func (a *agent) mailLogin(ctx context.Context, r port.Routine, s port.EmailTrigger) (string, port.Secret, error) {
	if a.keys.server == nil {
		return "", port.Secret{}, errNoVault
	}

	var (
		username string
		password port.Secret
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := tx.Bot(ctx, r.Bot)
		if err != nil {
			return err
		}

		username, password, err = a.keys.mailboxLogin(ctx, tx, b.Owner, s)

		return err
	})

	return username, password, err
}

// checkMail reads the new messages of the folder t of r watches and fires
// one run with every one that passes t's filter. The first check only marks
// where the folder stands, so the mail already there starts nothing, as
// does a folder whose UIDVALIDITY changed. A check that fails, on the
// mailbox item, the sign-in or the server, fails one run, and the checks
// after it stay quiet until one succeeds. A run skipped for a limit or a
// busy bot does not get the messages again.
func (a *agent) checkMail(ctx context.Context, r port.Routine, t port.Trigger, s port.EmailTrigger) error {
	before, err := readMark[mailMark](t.Cursor.Value)
	if err != nil {
		return err
	}

	now := time.Now()
	batch, err := a.readMailbox(ctx, r, s, before.MailMark)
	failed, isFailure := errors.AsType[*checkFailure](err)

	if err != nil && !isFailure {
		return err
	}

	mark, f := mailMark{MailMark: batch.Mark}, (*firing)(nil)

	switch {
	case isFailure:
		mark = mailMark{MailMark: before.MailMark, Failing: true}
		if !before.Failing {
			f = &firing{trigger: t.ID, actor: routineStream(r.ID), failure: &failed.failure}
		}
	case mailInput(s, batch.Messages) != "":
		f = &firing{trigger: t.ID, actor: routineStream(r.ID), input: mailInput(s, batch.Messages)}
	}

	value, err := markValue(mark)
	if err != nil {
		return err
	}

	return a.advance(ctx, check{routine: r, trigger: t, next: port.TriggerCursor{Value: value, CheckedAt: now}, fire: f})
}

// checkFailure fails a check of a trigger's source in a way its routine's
// owner can fix, which fails one run.
type checkFailure struct {
	failure port.RunFailure
}

func (e *checkFailure) Error() string { return fmt.Sprintf("%s: %s", e.failure.Cause, e.failure.Fix) }

func failedOn(cause port.RunFailureCause, fix string) error {
	return &checkFailure{port.RunFailure{Cause: cause, Fix: fix}}
}

// readMailbox reads the folder of s after mark with the mailbox item's
// login. A failure the owner can fix is a *checkFailure that says how;
// any other error is storage's.
func (a *agent) readMailbox(ctx context.Context, r port.Routine, s port.EmailTrigger, after port.MailMark) (port.MailBatch, error) {
	username, password, err := a.mailLogin(ctx, r, s)

	switch {
	case errors.Is(err, errNotMailbox), errors.Is(err, errNoVault):
		return port.MailBatch{}, failedOn(port.RunFailedCredentials, fmt.Sprintf(
			"Choose a login vault item of yours whose origins list https://%s and that holds the mailbox's username and password.", s.Host))
	case errors.Is(err, errUnmaskable):
		return port.MailBatch{}, failedOn(port.RunFailedCredentials, fmt.Sprintf(
			"The password in the mailbox's vault item is shorter than %d bytes, too short to keep out of the bot's view: give the mailbox a longer password and save it in the item.", port.MinMaskedBytes))
	case errors.Is(err, errKeyLocked):
		return port.MailBatch{}, failedOn(port.RunFailedSource,
			"The server cannot open your vault: ask its operator to restore the vault.key your data was made with.")
	case err != nil:
		return port.MailBatch{}, err
	case a.mail == nil:
		return port.MailBatch{}, failedOn(port.RunFailedSource, "This server reads no mail; ask its operator.")
	}

	batch, err := a.mail.ReadMail(ctx, port.MailQuery{
		Host: s.Host, Port: s.Port, Username: username, Password: password, Folder: s.Folder, After: after, Max: mailBatch,
	})

	switch {
	case errors.Is(err, port.ErrMailSignIn):
		return port.MailBatch{}, failedOn(port.RunFailedCredentials, fmt.Sprintf(
			"%s refused the sign-in: check the username and password in the mailbox's vault item.", s.Host))
	case err != nil:
		// Neither the failure nor the log quotes err: a mail server's
		// answer can echo the login it was sent.
		slog.WarnContext(ctx, "a mailbox could not be read", "routine", r.ID, "host", s.Host, "folder", s.Folder)

		return port.MailBatch{}, failedOn(port.RunFailedSource, fmt.Sprintf(
			"Check the host, port and folder of the trigger, and that the server is up: %s on %s:%d could not be read.", s.Folder, s.Host, s.Port))
	default:
		return batch, nil
	}
}

// mailInput lists the messages that pass s's filter for a run, empty when
// none does.
func mailInput(s port.EmailTrigger, msgs []port.MailMessage) string {
	var b strings.Builder

	for _, m := range msgs {
		from := strings.ToLower(string(m.From))
		if s.From != "" && !(port.TargetPattern{Kind: port.TargetRecipient, Value: s.From}).Covers(port.CallTarget{Kind: port.TargetRecipient, Value: from}) {
			continue
		}

		if s.SubjectContains != "" && !strings.Contains(strings.ToLower(string(m.Subject)), strings.ToLower(s.SubjectContains)) {
			continue
		}

		if b.Len() == 0 {
			fmt.Fprintf(&b, "New mail in %s on %s.\n", s.Folder, s.Host)
		}

		fmt.Fprintf(&b, "\n---\nFrom: %s\nSubject: %s\nDate: %s\n\n%s\n", m.From, m.Subject, m.Date.UTC().Format(time.RFC3339), m.Text)

		if m.Cut {
			b.WriteString("[the rest of the message was cut]\n")
		}
	}

	return b.String()
}
