package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.EmailConfirmations = (*App)(nil)

// maxConfirmationTokenLen bounds the token ConfirmEmail reads: the 43
// characters of 256 random bits, with room to spare.
const maxConfirmationTokenLen = 64

// ChangeEmail checks the password outside any transaction, as SignIn does,
// against the same limit of failures: a stolen session cannot guess it here
// any faster than at sign-in. It refuses an address in the email domain of a
// team's single sign-on, matched as StartSSO matches it, since that
// provider's sign-in creates the account of each such address. It refuses
// an account that single sign-on created before it asks for the password,
// which no one knows, and counts no failed sign-in: that account's address
// follows its provider's.
func (a *App) ChangeEmail(ctx context.Context, p port.Principal, req port.EmailChange) (port.Account, error) {
	if err := req.Validate(); err != nil {
		return port.Account{}, fmt.Errorf("change email: %w", err)
	}

	if p.Account.SSOCreated {
		return port.Account{}, fmt.Errorf("change email: %w", port.ErrSSOAddress)
	}

	attempt, ok := a.signIns.admit(asciiLower(p.Account.Email))
	if !ok {
		return port.Account{}, fmt.Errorf("change email: %w", port.ErrRateLimited)
	}

	matched, err := a.checkPassword(ctx, port.Credentials{Email: p.Account.Email, Password: req.Password})
	// p's address was read when the request was authenticated, and the
	// request may have waited for its body since: another account can have
	// the address by now, and its password is not the one this change needs.
	if err == nil && matched != p.Account.ID {
		err = port.ErrUnauthenticated
	}

	switch {
	case errors.Is(err, port.ErrUnauthenticated):
		return port.Account{}, fmt.Errorf("change email: %w", &port.InvalidError{Field: "password", Reason: "is not this account's password"})
	case err != nil:
		return port.Account{}, fmt.Errorf("change email: %w", err)
	}

	a.signIns.succeeded(attempt)

	var account port.Account

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		// Storage reads another letter case of the address as the same
		// address, so it changes nothing and keeps its confirmation.
		account, err = tx.Account(ctx, p.Account.ID)
		if err != nil || asciiLower(req.Email) == asciiLower(account.Email) {
			return err
		}

		switch prov, err := tx.SSOProviderByDomain(ctx, emailDomain(req.Email)); {
		case err == nil:
			return &port.SSODomainError{Issuer: prov.Issuer}
		case !errors.Is(err, port.ErrNotFound):
			return err
		}

		account, err = changeAddress(ctx, tx, account, req.Email)

		return err
	})
	if err != nil {
		return port.Account{}, fmt.Errorf("change email: %w", err)
	}

	return account, nil
}

// changeAddress stores email as the address of account, which clears its
// confirmation, logs the change as the account's own and returns the account
// as stored. It fails with ErrConflict when another account has the address.
func changeAddress(ctx context.Context, tx port.RepoTx, account port.Account, email string) (port.Account, error) {
	if err := tx.ChangeAccountEmail(ctx, account.ID, email); err != nil {
		return account, err
	}

	account.Email, account.EmailConfirmed = email, false

	return account, appendEvents(ctx, tx, accountStream(account.ID), fact{accountStream(account.ID), port.AccountEmailChanged{AccountID: account.ID, Email: email}})
}

// SendEmailConfirmation stores the link, at most MaxEmailConfirmations for
// the account and for its address, in one transaction, and mails it after
// the transaction, so a slow relay holds no lock. A relay that does not take
// the mail leaves no link: nobody has it.
func (a *App) SendEmailConfirmation(ctx context.Context, p port.Principal) error {
	if a.notices.mailer == nil || a.notices.origin == "" {
		return fmt.Errorf("send email confirmation: %w", port.ErrNoConfirmationMail)
	}

	token, h := newToken()
	now := time.Now()

	var account port.Account

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		account, err = tx.Account(ctx, p.Account.ID)
		if err != nil {
			return err
		}

		if account.EmailConfirmed {
			return fmt.Errorf("the address is confirmed already: %w", port.ErrConflict)
		}

		if err := tx.DeleteLapsedEmailConfirmations(ctx, now); err != nil {
			return err
		}

		if err := checkConfirmationRoom(ctx, tx, account); err != nil {
			return err
		}

		return tx.CreateEmailConfirmation(ctx, port.EmailConfirmationRecord{
			Hash: h, Account: account.ID, Email: account.Email, ExpiresAt: now.Add(port.EmailConfirmationLifetime),
		})
	})
	if err != nil {
		return fmt.Errorf("send email confirmation: %w", err)
	}

	if err := a.notices.mailer.SendNotice(ctx, confirmationEmail(account.Email, a.notices.origin, token)); err != nil {
		a.discardConfirmation(ctx, h)

		return fmt.Errorf("send email confirmation: %w", errors.Join(port.ErrUnavailable, err))
	}

	return nil
}

// checkConfirmationRoom fails with ErrRateLimited when the account has
// MaxEmailConfirmations links waiting, or its address has: a link for the
// address of another account that moved on, or of a past address of this
// one, counts, so no round of accounts and addresses gets more mail to one
// address than the cap allows.
func checkConfirmationRoom(ctx context.Context, tx port.RepoTx, account port.Account) error {
	ofAccount, err := tx.CountEmailConfirmationsOf(ctx, account.ID)
	if err != nil {
		return err
	}

	toAddress, err := tx.CountEmailConfirmationsTo(ctx, account.Email)
	if err != nil {
		return err
	}

	if ofAccount >= port.MaxEmailConfirmations || toAddress >= port.MaxEmailConfirmations {
		return fmt.Errorf("the account has %d links waiting and its address %d: %w", ofAccount, toAddress, port.ErrRateLimited)
	}

	return nil
}

// discardConfirmation takes back the link of h, which no mail carries. It
// reports nothing: a link left behind lapses, and counts until then.
func (a *App) discardConfirmation(ctx context.Context, h port.TokenHash) {
	_ = a.repo.Tx(context.WithoutCancel(ctx), func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.TakeEmailConfirmation(ctx, h)

		return err
	})
}

// confirmationEmail is the one mail an unconfirmed address gets. Every word
// of it is the server's: the address is the only thing it takes from the
// asker, and the person it goes to cannot be told whose account asked. The
// token follows a #, so it reaches no server log or Referer until the person
// confirms.
func confirmationEmail(to, origin, token string) port.NoticeEmail {
	return port.NoticeEmail{
		To:      to,
		Subject: "Confirm your email address for dalbang",
		Text: strings.Join([]string{
			"Someone asked dalbang at " + origin + " to send notifications to this address. If that was you, open this link to allow it:",
			origin + "/confirm-email#" + token,
			"The link works once and for one hour. If you did not ask, ignore this email: dalbang sends nothing else to this address until the link is opened.",
		}, "\n\n"),
	}
}

// ConfirmEmail spends the link in the transaction that confirms, and a link
// it refuses is spent too: a refusal returns nil from the transaction, so
// the take commits, and fails after it, as ExchangeAppCode does.
func (a *App) ConfirmEmail(ctx context.Context, token string) (string, error) {
	if token == "" || len(token) > maxConfirmationTokenLen {
		return "", fmt.Errorf("confirm email: %w", &port.InvalidError{Field: "token", Reason: "must be the token of the link"})
	}

	var (
		email   string
		refused error
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.TakeEmailConfirmation(ctx, hashToken(token))

		switch {
		case errors.Is(err, port.ErrNotFound):
			refused = port.ErrNotFound

			return nil
		case err != nil:
			return err
		case !time.Now().Before(rec.ExpiresAt):
			refused = port.ErrExpired

			return nil
		}

		account, err := tx.Account(ctx, rec.Account)
		if err != nil {
			return err
		}

		if asciiLower(account.Email) != asciiLower(rec.Email) {
			refused = port.ErrConflict

			return nil
		}

		email = account.Email

		if account.EmailConfirmed {
			return nil
		}

		if err := tx.ConfirmAccountEmail(ctx, account.ID); err != nil {
			return err
		}

		return appendEvents(ctx, tx, accountStream(account.ID), fact{accountStream(account.ID), port.AccountEmailConfirmed{AccountID: account.ID, Email: account.Email}})
	})

	switch {
	case err != nil:
		return "", fmt.Errorf("confirm email: %w", err)
	case refused != nil:
		return "", fmt.Errorf("confirm email: %w", refused)
	default:
		return email, nil
	}
}
