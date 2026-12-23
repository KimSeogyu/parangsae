package venuehttp

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadBoundedReturnsTheWholeBodyOrTheCallersError(t *testing.T) {
	tooLarge, broken := errors.New("too large"), errors.New("broken")
	if b, err := ReadBounded(strings.NewReader("12345"), 5, tooLarge); err != nil || string(b) != "12345" {
		t.Fatalf("a body at the limit: got %q, %v", b, err)
	}
	if b, err := ReadBounded(strings.NewReader("123456"), 5, tooLarge); b != nil || !errors.Is(err, tooLarge) {
		t.Fatalf("a body over the limit: got %q, %v", b, err)
	}
	if b, err := ReadBounded(io.MultiReader(strings.NewReader("12"), iotest.ErrReader(broken)), 5, tooLarge); b != nil || !errors.Is(err, broken) || errors.Is(err, tooLarge) {
		t.Fatalf("a broken body: got %q, %v", b, err)
	}
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error {
	c.closed = true
	return nil
}

func TestQuoteOnlyTransportClosesTheBodyOfARefusedRequest(t *testing.T) {
	refused := errors.New("refused")
	transport := QuoteOnlyTransport{
		Next:    http.DefaultTransport,
		Server:  &url.URL{Scheme: "https", Host: "venue.test"},
		Allows:  func(string, string) bool { return false },
		Refused: refused,
	}
	body := &closeRecorder{Reader: strings.NewReader("order")}
	req, err := http.NewRequest(http.MethodPost, "https://venue.test/order", body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, refused) || err.Error() != "refused: POST /order" || !body.closed {
		t.Fatalf("err=%v closed=%v", err, body.closed)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestQuoteOnlyTransportSendsOnlyPlainPathsToItsServer(t *testing.T) {
	refused, reached := errors.New("refused"), errors.New("reached the network")
	transport := QuoteOnlyTransport{
		Next:    roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, reached }),
		Server:  &url.URL{Scheme: "https", Host: "venue.test"},
		Allows:  func(_, path string) bool { return strings.HasPrefix(path, "/quotes/") },
		Refused: refused,
	}
	for _, tc := range []struct {
		name, url, hostHeader string
		want                  error
	}{
		{"allowed path", "https://venue.test/quotes/AAPL", "venue.test", reached},
		{"allowed path without a Host header", "https://venue.test/quotes/AAPL", "", reached},
		{"another server without a Host header", "https://other.test/quotes/AAPL", "", refused},
		{"another server behind the venue Host header", "https://other.test/quotes/AAPL", "venue.test", refused},
		{"another Host header", "https://venue.test/quotes/AAPL", "other.test", refused},
		{"escaped slash in an allowed path", "https://venue.test/quotes/a%2Fb", "venue.test", refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tc.hostHeader
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
