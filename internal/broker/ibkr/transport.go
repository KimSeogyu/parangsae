package ibkr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
	"github.com/KimSeogyu/parangsae/internal/execution"
)

type httpResult struct {
	statusCode int
	body       []byte
}

type transientError struct {
	err error
}

func (e *transientError) Error() string { return e.err.Error() }

func (e *transientError) Unwrap() error { return e.err }

func markTransient(err error) error {
	return &transientError{err: err}
}

func isTransientStatus(statusCode int) bool {
	return statusCode >= http.StatusInternalServerError || statusCode == http.StatusTooManyRequests
}

func isTransientFailure(err error) bool {
	var te *transientError
	return errors.As(err, &te) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	if c.cfg.SessionCookie != "" {
		req.Header.Set("Cookie", c.cfg.SessionCookie)
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
}

func (c *Client) doGet(ctx context.Context, rawURL string) (httpResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return httpResult{}, c.scrubErr(err)
	}
	c.setHeaders(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return httpResult{}, markTransient(c.scrubErr(err))
	}
	body, readErr := venuehttp.ReadBounded(resp.Body, MaxResponseBytes, ErrResponseTooLarge)
	_ = resp.Body.Close()
	if readErr != nil {
		if !errors.Is(readErr, ErrResponseTooLarge) {
			return httpResult{}, markTransient(c.scrubErr(readErr))
		}
		return httpResult{}, readErr
	}
	return httpResult{statusCode: resp.StatusCode, body: body}, nil
}

func (c *Client) prepareWrite(ctx context.Context, method, endpoint string, payload any) (*http.Request, error) {
	if err := c.requirePaperAccount(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, c.scrubErr(err))
	}
	c.setHeaders(req)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	return req, nil
}

func (c *Client) sendWrite(req *http.Request) (httpResult, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return httpResult{}, c.scrubErr(err)
	}
	body, readErr := venuehttp.ReadBounded(resp.Body, MaxResponseBytes, ErrResponseTooLarge)
	_ = resp.Body.Close()
	if readErr != nil {
		return httpResult{}, c.scrubErr(readErr)
	}
	return httpResult{statusCode: resp.StatusCode, body: body}, nil
}

func (c *Client) doJSONPost(ctx context.Context, endpoint string, payload any) (httpResult, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return httpResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return httpResult{}, c.scrubErr(err)
	}
	c.setHeaders(req)
	return c.sendWrite(req)
}

func isDefinitiveRejectStatus(statusCode int) bool {
	return statusCode == http.StatusBadRequest ||
		statusCode == http.StatusForbidden ||
		statusCode == http.StatusConflict ||
		statusCode == http.StatusUnprocessableEntity
}
