package hyperliquid

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type rateBucket struct {
	mu       sync.Mutex
	last     time.Time
	interval time.Duration
}

func (b *rateBucket) wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.interval <= 0 {
		return nil
	}
	b.mu.Lock()
	now := time.Now()
	prev := b.last
	reserved := now
	var delay time.Duration
	if !prev.IsZero() {
		if next := prev.Add(b.interval); next.After(now) {
			delay = next.Sub(now)
			reserved = next
		}
	}
	b.last = reserved
	b.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	if err := sleepCtx(ctx, delay); err != nil {
		b.mu.Lock()
		if b.last.Equal(reserved) {
			b.last = prev
		}
		b.mu.Unlock()
		return err
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type httpTransport struct {
	cfg      Config
	baseURL  string
	infoEP   spec.EndpointSpec
	http     *http.Client
	regular  rateBucket
	priority rateBucket
}

type httpResponse struct {
	statusCode   int
	body         []byte
	headerDateMs int64
}

func newHTTPTransport(cfg Config) (*httpTransport, error) {
	u, err := venuehttp.ParseAllowedEndpoint(cfg.Registry, spec.VenueIDHyperliquid, cfg.Realm.Env, cfg.RESTBaseURL)
	if err != nil {
		return nil, err
	}
	infoEP, err := infoEndpointSpec(cfg.RESTBaseURL)
	if err != nil {
		return nil, err
	}
	regInt := cfg.RegularInterval
	prioInt := cfg.PriorityInterval
	if !venuehttp.IsLoopbackHost(u.Hostname()) {
		if regInt == 0 {
			regInt = 50 * time.Millisecond
		}
		if prioInt == 0 {
			prioInt = 10 * time.Millisecond
		}
	}
	return &httpTransport{
		cfg:     cfg,
		baseURL: strings.TrimRight(u.String(), "/"),
		infoEP:  infoEP,
		http: &http.Client{
			Timeout:       cfg.HTTPTimeout,
			CheckRedirect: venuehttp.RefuseRedirects(ErrAPIRejected),
		},
		regular:  rateBucket{interval: regInt},
		priority: rateBucket{interval: prioInt},
	}, nil
}

func (t *httpTransport) scrubber() venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"agentPrivateKey", "signature", "privateKey"},
		Secrets: []string{t.cfg.Creds.AgentPrivateKey, strip0x(t.cfg.Creds.AgentPrivateKey)},
	}
}

func (t *httpTransport) scrubErr(err error) error {
	return t.scrubber().Error(err)
}

func (t *httpTransport) scrubText(s string) string {
	return t.scrubber().Text(s)
}

func (t *httpTransport) postInfo(ctx context.Context, body []byte) (httpResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := t.regular.wait(ctx); err != nil {
		return httpResponse{}, err
	}
	resp, err := venuehttp.PostReadRPC(ctx, t.http, venuehttp.ReadRPCRequest{
		Registry: t.cfg.Registry,
		Venue:    spec.VenueIDHyperliquid,
		Env:      t.cfg.Realm.Env,
		Endpoint: t.infoEP,
		Body:     body,
	})
	if err != nil {
		return httpResponse{}, t.scrubErr(err)
	}
	return t.finishResponse(resp)
}

func (t *httpTransport) postExchange(ctx context.Context, body []byte, priority bool) (httpResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := t.pace(ctx, priority); err != nil {
		return httpResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL+"/exchange", bytes.NewReader(body))
	if err != nil {
		return httpResponse{}, t.scrubErr(err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := t.http.Do(req)
	if err != nil {
		return httpResponse{}, t.scrubErr(err)
	}
	return t.finishResponse(resp)
}

func (t *httpTransport) pace(ctx context.Context, priority bool) error {
	if priority {
		return t.priority.wait(ctx)
	}
	return t.regular.wait(ctx)
}

func (t *httpTransport) finishResponse(resp *http.Response) (httpResponse, error) {
	defer func() { _ = resp.Body.Close() }()
	raw, err := venuehttp.ReadBounded(resp.Body, MaxResponseBytes, ErrResponseTooLarge)
	if err != nil {
		return httpResponse{}, t.scrubErr(err)
	}
	var dateMs int64
	if rawDate := strings.TrimSpace(resp.Header.Get("Date")); rawDate != "" {
		if parsed, perr := http.ParseTime(rawDate); perr == nil {
			dateMs = parsed.UTC().UnixMilli()
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpResponse{statusCode: resp.StatusCode, body: raw, headerDateMs: dateMs}, fmt.Errorf("%w: status=%d body=%s", ErrAPIRejected, resp.StatusCode, t.scrubText(string(raw)))
	}
	return httpResponse{statusCode: resp.StatusCode, body: raw, headerDateMs: dateMs}, nil
}
