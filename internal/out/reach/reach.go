// Package reach tells, for the model adapters, a failure to reach a
// provider over HTTP from everything else that can fail a request: the
// exchange breaking on the way, before or during the answer, is worth
// another try, while an answer the provider sent is not.
package reach

import (
	"errors"
	"io"
	"net"
	"net/http"
)

// Mark sends req with next and marks every error reading the response's
// body, so Failed knows it. Its signature is that of an SDK middleware.
func Mark(req *http.Request, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	res, err := next(req)
	if err != nil {
		return nil, err
	}

	res.Body = markedBody{res.Body}

	return res, nil
}

// Failed reports whether err is the exchange breaking on the way: a network
// error, a connection cut mid-body, or any error reading the body of a
// response Mark marked, such as an HTTP/2 stream reset or GOAWAY, which
// net/http reports as types of its own.
func Failed(err error) bool {
	_, isNet := errors.AsType[net.Error](err)

	return isNet || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, new(*readError))
}

// markedBody marks each error reading its body but io.EOF, which readers
// compare by identity.
type markedBody struct {
	io.ReadCloser
}

func (b markedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &readError{err}
	}

	return n, err
}

// readError is an error reading a response body.
type readError struct {
	err error
}

func (e *readError) Error() string { return "read the response: " + e.err.Error() }

func (e *readError) Unwrap() error { return e.err }
