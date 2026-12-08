package anthropic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"

	"gosuda.org/dalbang/internal/port"
)

var (
	// errProtocol marks an answer the adapter cannot follow: an event, block,
	// delta or stop reason it does not know, or one out of order.
	errProtocol = errors.New("anthropic: protocol violation")
	// errCutShort is a stream that ended without an error before
	// message_stop, as when the connection closes between events.
	errCutShort = fmt.Errorf("anthropic: the answer ended before message_stop: %w", port.ErrUnavailable)
)

// failure is what Generate yields for err: the cause of ctx once ctx has
// ended, and err marked ErrUnavailable when a later try may succeed.
func failure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	if unavailable(err) && !errors.Is(err, port.ErrUnavailable) {
		return fmt.Errorf("anthropic: %w: %w", port.ErrUnavailable, err)
	}

	return err
}

// unavailable reports whether err says the API could not be reached, is
// overloaded or limits the rate. An error event inside a stream arrives with
// the status 200 of the stream, so its type decides.
func unavailable(err error) bool {
	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		switch apiErr.Type() {
		case sdk.ErrorTypeRateLimitError, sdk.ErrorTypeOverloadedError, sdk.ErrorTypeAPIError, sdk.ErrorTypeTimeoutError:
			return true
		default:
			return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= http.StatusInternalServerError
		}
	}

	_, isNet := errors.AsType[net.Error](err)

	return isNet || errors.Is(err, io.ErrUnexpectedEOF)
}
