package kis

import (
	"errors"
	"io"
	"net/http"
)

type transientError struct {
	err error
}

func (e *transientError) Error() string { return e.err.Error() }

func (e *transientError) Unwrap() error { return e.err }

func markTransient(err error) error {
	return &transientError{err: err}
}

func isTransientStatus(statusCode int, body []byte) bool {
	return statusCode >= http.StatusInternalServerError || isRateLimitBody(body)
}

func (c *client) readTransportBody(r io.Reader, tok string) ([]byte, error) {
	body, err := readBounded(r, MaxResponseBytes)
	if err != nil && !errors.Is(err, ErrResponseTooLarge) {
		return nil, markTransient(c.scrubErrWithToken(err, tok))
	}
	return body, err
}
