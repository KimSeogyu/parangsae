package kis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/KimSeogyu/parangsae/internal/execution"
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

func isTransientFailure(err error) bool {
	var te *transientError
	return errors.As(err, &te) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (c *Client) fetchOrderStatusRows(ctx context.Context, cq ccldQuery) ([]kisDailyCcldRow, error) {
	rows, err := c.fetchDailyCcld(ctx, cq)
	if err != nil && isTransientFailure(err) {
		return nil, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
	}
	return rows, err
}

func (c *Client) readTransportBody(r io.Reader, tok string) ([]byte, error) {
	body, err := readBounded(r, MaxResponseBytes)
	if err != nil && !errors.Is(err, ErrResponseTooLarge) {
		return nil, markTransient(c.scrubErrWithToken(err, tok))
	}
	return body, err
}
