package port_test

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestClassify_codeSurvivesWrapping: clients branch on these exact strings,
// so each port error keeps its code however deep a use case wraps it.
func TestClassify_codeSurvivesWrapping(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{port.ErrNotFound, "not_found"},
		{port.ErrConflict, "conflict"},
		{port.ErrUnauthenticated, "unauthenticated"},
		{port.ErrForbidden, "forbidden"},
		{&port.InvalidError{Field: "email", Reason: "must be an address"}, "invalid"},
		{port.ErrSetupClaimed, "setup_claimed"},
		{port.ErrExpired, "expired"},
		{port.ErrRateLimited, "rate_limited"},
		{port.ErrUnavailable, "unavailable"},
		{port.ErrNoComputerBackend, "unavailable"},
		{port.ErrNoSpeech, "unavailable"},
		{port.ErrNoRealtime, "unavailable"},
		{&port.TransitionError{From: port.StateBooting, To: port.StateResetting}, "conflict"},
		{port.ErrNoTeams, "forbidden"},
		{&port.RoutineLimitError{Limit: port.LimitRoutinesPerBot}, "conflict"},
		{&port.RoutineLimitError{Limit: port.LimitRunGap}, "rate_limited"},
		{&port.RoutineLimitError{Limit: port.LimitRunsPerHour}, "rate_limited"},
	}

	for _, tc := range cases {
		err := fmt.Errorf("accept invite: %w", fmt.Errorf("load invite: %w", tc.err))
		if got, _ := port.Classify(err); string(got) != tc.want {
			t.Errorf("Classify(%q) code = %q, want %q", err, got, tc.want)
		}
	}
}

// TestClassify_internalWithoutPortError: an error whose chain holds no port
// error, even one with the same text, must not borrow a code it was not given.
func TestClassify_internalWithoutPortError(t *testing.T) {
	for _, err := range []error{
		errors.New("disk full"),
		errors.New("not found"),
		fmt.Errorf("commit: %w", errors.New("database is locked")),
	} {
		if got, _ := port.Classify(err); string(got) != "internal" {
			t.Errorf("Classify(%q) code = %q, want internal", err, got)
		}
	}
}

// TestClassify_messageLeavesOutWrappedText: the context and causes around a
// port error can name files, hosts and other people's accounts, so none of
// it may reach the client message.
func TestClassify_messageLeavesOutWrappedText(t *testing.T) {
	marker := rand.Text()
	cause := errors.New("sqlite: open /var/lib/" + marker + ": disk I/O error")

	for _, err := range []error{
		fmt.Errorf("sign in %s@example.com: %w", marker, port.ErrUnauthenticated),
		fmt.Errorf("revoke session %s: %w", marker, errors.Join(cause, port.ErrUnavailable)),
		fmt.Errorf("create account: %w", errors.Join(cause, &port.InvalidError{Field: "name", Reason: "must not be blank"})),
		fmt.Errorf("query accounts: %w", cause),
	} {
		_, msg := port.Classify(err)
		if msg == "" || strings.Contains(msg, marker) || strings.Contains(msg, "sqlite") {
			t.Errorf("Classify(%q) message = %q, want a non-empty message without the wrapped text", err, msg)
		}
	}
}

// TestClassify_invalidNamesFieldAndReason: a client can only correct its
// input when the message says which field is wrong and why.
func TestClassify_invalidNamesFieldAndReason(t *testing.T) {
	err := fmt.Errorf("setup: %w", &port.InvalidError{Field: "password", Reason: "must be 15 to 256 characters"})

	_, msg := port.Classify(err)
	if !strings.Contains(msg, "password") || !strings.Contains(msg, "must be 15 to 256 characters") {
		t.Errorf("Classify(%q) message = %q, want the field and the reason", err, msg)
	}
}
