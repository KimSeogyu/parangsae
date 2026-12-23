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
