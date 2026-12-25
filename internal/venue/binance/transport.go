package binance

import (
	"context"
	"io"
	"net/http"
	"net/url"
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
	http     *http.Client
	regular  rateBucket
	priority rateBucket
	nowFn    func() time.Time
}

func newHTTPTransport(cfg Config) (*httpTransport, error) {
	u, err := venuehttp.ParseAllowedEndpoint(cfg.Registry, spec.VenueIDBinance, cfg.Realm.Env, cfg.RESTBaseURL)
	if err != nil {
		return nil, err
	}
	regInterval := cfg.RegularInterval
	prioInterval := cfg.PriorityInterval
	if !venuehttp.IsLoopbackHost(u.Hostname()) {
		if regInterval == 0 {
			regInterval = 50 * time.Millisecond
		}
		if prioInterval == 0 {
			prioInterval = 10 * time.Millisecond
		}
	}
	return &httpTransport{
		cfg:     cfg,
		baseURL: strings.TrimRight(u.String(), "/"),
		http: &http.Client{
			Timeout:       cfg.HTTPTimeout,
			CheckRedirect: venuehttp.RefuseRedirects(ErrAPIRejected),
		},
		regular:  rateBucket{interval: regInterval},
		priority: rateBucket{interval: prioInterval},
		nowFn:    func() time.Time { return time.Now().UTC() },
	}, nil
}

type restRequest struct {
	method   string
	path     string
	query    url.Values
	signed   bool
	apiKey   bool
	priority bool
}

type httpResponse struct {
	statusCode int
	body       []byte
}

func (t *httpTransport) do(ctx context.Context, r restRequest) (httpResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := t.pace(ctx, r.priority); err != nil {
		return httpResponse{}, err
	}
	rawURL := t.buildURL(r)
	req, err := http.NewRequestWithContext(ctx, r.method, rawURL, nil)
	if err != nil {
		return httpResponse{}, scrubErr(err, t.cfg.Creds.APIKey, t.cfg.Creds.APISecret)
	}
	if r.signed || r.apiKey {
		req.Header.Set("X-MBX-APIKEY", t.cfg.Creds.APIKey)
	}
	resp, err := t.http.Do(req)
	if err != nil {
		return httpResponse{}, scrubErr(err, t.cfg.Creds.APIKey, t.cfg.Creds.APISecret)
	}
	body, readErr := t.readBody(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return httpResponse{}, readErr
	}
	return httpResponse{statusCode: resp.StatusCode, body: body}, nil
}

func (t *httpTransport) pace(ctx context.Context, priority bool) error {
	if priority {
		return t.priority.wait(ctx)
	}
	return t.regular.wait(ctx)
}

func (t *httpTransport) buildURL(r restRequest) string {
	full := t.baseURL + r.path
	if r.signed {
		tsMs := t.nowFn().UnixMilli()
		qs := signQuery(r.query, t.cfg.Creds.APISecret, tsMs, t.cfg.RecvWindowMs)
		return full + "?" + qs
	}
	if len(r.query) > 0 {
		return full + "?" + r.query.Encode()
	}
	return full
}

func (t *httpTransport) readBody(r io.Reader) ([]byte, error) {
	body, err := venuehttp.ReadBounded(r, MaxResponseBytes, ErrResponseTooLarge)
	if err != nil {
		return nil, scrubErr(err, t.cfg.Creds.APIKey, t.cfg.Creds.APISecret)
	}
	return body, nil
}
