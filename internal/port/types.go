package port

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Identifiers are opaque: store and compare them, never parse them.
type (
	AccountID string
	SessionID string
	InviteID  string
)

// UntrustedText comes from outside: pages, mail and files. It is shown and
// reasoned about but never counts as an instruction, and reading it taints
// the turn that read it.
type UntrustedText string

// Role is an account's role on the instance.
type Role string

// The instance roles. Only an admin may invite.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Validate rejects every other role; letter case counts.
func (r Role) Validate() error {
	switch r {
	case RoleAdmin, RoleMember:
		return nil
	default:
		return &InvalidError{Field: "role", Reason: "must be admin or member"}
	}
}

// Account is a person who can sign in. Email keeps the letter case it was
// given with; storage matches it ignoring ASCII letter case.
type Account struct {
	ID        AccountID
	Email     string
	Name      string
	Role      Role
	CreatedAt time.Time
	// EmailConfirmed is whether the server may mail Email. The operator, who
	// claimed the instance with the setup token, confirmed the first admin's
	// address by naming it, and an invite confirmed the address it names; the
	// holder of any other address confirms it by opening the link the server
	// mails to it (EmailConfirmations). An address that only its holder named
	// could be anyone's, so the server mails it that link and nothing else.
	// Changing Email clears it, but the provider's verified address that an
	// SSOCreated account takes at a sign-in (SSOSignIn) keeps it.
	EmailConfirmed bool
	// SSOCreated is whether a single sign-on sign-in created the account, so
	// its password is 256 random bits that no one knows. ChangeEmail, which
	// needs that password, refuses it: its Email follows the provider's. An
	// account that linked single sign-on from a session has a password of its
	// own and is not SSOCreated.
	SSOCreated bool
}

// Principal is who an authenticated request acts for: the account and the
// session whose access token the request carried.
type Principal struct {
	Account   Account
	SessionID SessionID
}

// InstanceAdmin fails with ErrForbidden unless p is the instance admin. A
// use case that is the admin's alone asks it first, and so does its route,
// before it reads the request, so another caller is forbidden whatever it
// sends.
func (p Principal) InstanceAdmin() error {
	if p.Account.Role != RoleAdmin {
		return fmt.Errorf("only the instance admin may: %w", ErrForbidden)
	}

	return nil
}

// Session is what a client holds after signing in: an access token for
// requests and a refresh token that rotates on every use. The tokens are raw
// secrets that leave the server once, here; storage keeps only their hashes.
type Session struct {
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
}

// Credentials sign in to an existing account.
type Credentials struct {
	Email    string
	Password string
}

// Validate checks shape only and holds the password to no minimum length,
// so an account whose password predates a stricter minimum can still sign in.
func (c Credentials) Validate() error {
	return errors.Join(checkEmail(c.Email), checkPassword(c.Password, 1))
}

// SetupClaim claims a new instance with the setup token from the operator
// log, and names its first admin.
type SetupClaim struct {
	Token    string
	Email    string
	Name     string
	Password string
}

// Validate reports every invalid field; Classify shows the first.
func (c SetupClaim) Validate() error {
	return errors.Join(
		required("token", c.Token),
		checkEmail(c.Email),
		checkName(c.Name),
		checkPassword(c.Password, minNewPassword),
	)
}

// InviteRequest is what an admin, or a team's owner or manager, asks for:
// the role of the account to be created, optionally the one email address
// that may accept, and the role in the asker's team the holder takes.
type InviteRequest struct {
	Email string // empty: whoever holds the code may accept
	Role  Role
	// TeamRole places the holder into the asker's team, as a manager or a
	// member; empty, the invite is onto the server alone. A team invite
	// makes an instance member, never an admin and never a team owner.
	TeamRole TeamRole
}

// Validate reports every invalid field; Classify shows the first.
func (r InviteRequest) Validate() error {
	var email, team error
	if r.Email != "" {
		email = checkEmail(r.Email)
	}

	switch {
	case r.TeamRole == "":
	case r.TeamRole != TeamManager && r.TeamRole != TeamMember:
		team = &InvalidError{Field: "team_role", Reason: "must be manager or member"}
	case r.Role != RoleMember:
		team = &InvalidError{Field: "role", Reason: "must be member for an invite into a team"}
	}

	return errors.Join(email, r.Role.Validate(), team)
}

// Invite lets one person create an account. CreateInvite returns it with
// Code set, the only time the code exists on the server: storage keeps its
// hash.
type Invite struct {
	ID        InviteID
	Code      string
	Email     string // empty: whoever holds the code may accept
	Role      Role
	ExpiresAt time.Time
	CreatedBy AccountID
	// Team and TeamRole place the holder into a team; both are empty for an
	// invite onto the server alone.
	Team     TeamID
	TeamRole TeamRole
}

// InviteAcceptance creates an account with an invite code.
type InviteAcceptance struct {
	Code     string
	Email    string
	Name     string
	Password string
}

// Validate reports every invalid field; Classify shows the first.
func (a InviteAcceptance) Validate() error {
	return errors.Join(
		required("code", a.Code),
		checkEmail(a.Email),
		checkName(a.Name),
		checkPassword(a.Password, minNewPassword),
	)
}

const (
	// RFC 5321 caps a path at 256 octets, two of them the angle brackets.
	maxEmailBytes = 254
	maxNameRunes  = 100
	// NIST SP 800-63B-4 section 3.1.1.2 asks for at least 15 characters when
	// a password is the only factor, and for allowing at least 64.
	minNewPassword   = 15
	maxPasswordRunes = 256
)

func required(field, s string) error {
	if s == "" {
		return &InvalidError{Field: field, Reason: "must not be empty"}
	}

	return nil
}

func checkEmail(s string) error {
	if len(s) <= maxEmailBytes {
		addr, err := mail.ParseAddress(s)
		if err == nil && addr.Name == "" && addr.Address == s {
			return nil
		}
	}

	return &InvalidError{
		Field:  "email",
		Reason: fmt.Sprintf("must be a bare address such as ada@example.com, at most %d bytes", maxEmailBytes),
	}
}

func checkName(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return &InvalidError{Field: "name", Reason: "must not be blank"}
	case !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl):
		return &InvalidError{Field: "name", Reason: "must be text without control characters"}
	case utf8.RuneCountInString(s) > maxNameRunes:
		return &InvalidError{Field: "name", Reason: fmt.Sprintf("must be at most %d characters", maxNameRunes)}
	default:
		return nil
	}
}

// checkText accepts UTF-8 text of at most maxRunes characters with no
// control characters but newline and tab.
func checkText(field, s string, maxRunes int) error {
	control := func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }

	switch {
	case !utf8.ValidString(s) || strings.ContainsFunc(s, control):
		return &InvalidError{Field: field, Reason: "must be text without control characters other than newline and tab"}
	case utf8.RuneCountInString(s) > maxRunes:
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must be at most %d characters", maxRunes)}
	default:
		return nil
	}
}

func checkPassword(s string, minRunes int) error {
	if n := utf8.RuneCountInString(s); n < minRunes || n > maxPasswordRunes {
		return &InvalidError{
			Field:  "password",
			Reason: fmt.Sprintf("must be %d to %d characters", minRunes, maxPasswordRunes),
		}
	}

	return nil
}
