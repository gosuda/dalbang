package port

import "errors"

// Code is a stable error code of the HTTP error contract
// {code, message, request_id}. Clients branch on it, so a released code keeps
// its meaning.
type Code string

// The codes of the error contract; internal/in/http maps each to a status.
const (
	CodeNotFound        Code = "not_found"
	CodeConflict        Code = "conflict"
	CodeUnauthenticated Code = "unauthenticated"
	CodeForbidden       Code = "forbidden"
	CodeInvalid         Code = "invalid"
	CodeSetupClaimed    Code = "setup_claimed"
	CodeExpired         Code = "expired"
	CodeRateLimited     Code = "rate_limited"
	CodeUnavailable     Code = "unavailable"
	CodeInternal        Code = "internal"
	CodeSSODomain       Code = "sso_domain"
)

// The port errors. A failure carries a code only when its chain holds one of
// these or an *InvalidError; any other failure is internal. A use case that
// must not pass on a code, such as not_found for an account its own session
// names, returns a new error instead of wrapping the port error. The text of
// each is the message a client sees.
var (
	ErrNotFound        error = &codeError{code: CodeNotFound, text: "not found"}
	ErrConflict        error = &codeError{code: CodeConflict, text: "conflicts with existing data"}
	ErrUnauthenticated error = &codeError{code: CodeUnauthenticated, text: "not authenticated"}
	ErrForbidden       error = &codeError{code: CodeForbidden, text: "not allowed"}
	ErrSetupClaimed    error = &codeError{code: CodeSetupClaimed, text: "this instance is already set up"}
	ErrExpired         error = &codeError{code: CodeExpired, text: "expired"}
	ErrRateLimited     error = &codeError{code: CodeRateLimited, text: "too many requests"}
	ErrUnavailable     error = &codeError{code: CodeUnavailable, text: "temporarily unavailable"}

	// ErrSSOAddress refuses a change of address to an account that single
	// sign-on created. It has the code of an *SSODomainError but is not one:
	// no address would do, since the account's follows its provider's, so its
	// text says where to change it.
	ErrSSOAddress error = &codeError{code: CodeSSODomain, text: "this account's address follows its single sign-on provider: change it there"}

	// ErrNoComputerBackend refuses a computer use case on a server started
	// without a computer backend. It has the code of ErrUnavailable but is not
	// one: no retry gets past it, so its text names the fix.
	ErrNoComputerBackend error = &codeError{
		code: CodeUnavailable,
		text: "this server runs no computers because it has no computer backend; the operator must set computers.image in the server's config to the desktop image",
	}

	// ErrNoConfirmationMail refuses to confirm an address on a server that
	// cannot mail the link. It has the code of ErrUnavailable but is not one:
	// no retry gets past it, so its text names the fix.
	ErrNoConfirmationMail error = &codeError{
		code: CodeUnavailable,
		text: "this server cannot mail a link that confirms an email address because it has no mail relay or no public origin; the operator must set mail.host and listen.public_origin in the server's config",
	}

	// ErrNoSpeech refuses a voice use case on a server started without a
	// speech endpoint, and ErrNoRealtime a realtime conversation on one
	// started without a realtime model. Like ErrNoComputerBackend, each has
	// the code of ErrUnavailable but is not one, so its text names the fix.
	ErrNoSpeech error = &codeError{
		code: CodeUnavailable,
		text: "this server takes no voice because it has no speech endpoint; the operator must set speech.base_url in the server's config",
	}
	ErrNoRealtime error = &codeError{
		code: CodeUnavailable,
		text: "this server holds no realtime conversations because it has no realtime model; the operator must set speech.realtime_model in the server's config",
	}

	// ErrVoiceBudget ends a realtime conversation once its account has used
	// the month's token budget. It has the code of ErrUnavailable but is not
	// one: no retry gets past it before the month turns, so its text says so.
	ErrVoiceBudget error = &codeError{
		code: CodeUnavailable,
		text: "this account has used its token budget for the month, so the conversation ended; typing still works, and the bot's tasks stop at the budget too",
	}
)

// InvalidError rejects one input field. Field names it as the API does, in
// snake_case, and Reason says what a valid value looks like; both are text a
// client may see.
type InvalidError struct {
	Field  string
	Reason string
}

func (e *InvalidError) Error() string { return e.Field + ": " + e.Reason }

func (*InvalidError) errorCode() Code { return CodeInvalid }

// SSODomainError refuses an account an address in the email domain of a
// team's single sign-on. The provider at Issuer owns that domain's
// addresses: its first sign-in for one creates the holder's account, and
// an account that held the address first would shut the holder out.
type SSODomainError struct {
	Issuer string
}

func (e *SSODomainError) Error() string {
	return "addresses in this domain belong to the single sign-on at " + e.Issuer + ": sign in with it instead"
}

func (*SSODomainError) errorCode() Code { return CodeSSODomain }

// Classify returns the code of err and the message a client may see. Both
// come from the first port error in err's chain and never from the text
// wrapped around it, so context and causes stay in the server log. An err
// whose chain holds no port error is CodeInternal.
func Classify(err error) (Code, string) {
	if c, ok := errors.AsType[coded](err); ok {
		return c.errorCode(), c.Error()
	}

	return CodeInternal, "internal error"
}

type coded interface {
	error
	errorCode() Code
}

type codeError struct {
	code Code
	text string
}

func (e *codeError) Error() string { return e.text }

func (e *codeError) errorCode() Code { return e.code }
