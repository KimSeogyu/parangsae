package kis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	BaseURLLive                    = "https://openapi.koreainvestment.com:9443"
	BaseURLPaper                   = "https://openapivts.koreainvestment.com:29443"
	MaxResponseBytes         int64 = 16 << 20
	maxContPages                   = 50
	maxTokenCacheBytes       int64 = 64 * 1024
	maxTokenExpiresInSec     int64 = 30 * 24 * 3600
	DailyRowFinalAfterClose        = 150 * time.Minute
	unattributedSkewBeforeUs int64 = 10 * 1_000_000
	unattributedSkewAfterUs  int64 = 60 * 1_000_000
)

var (
	ErrMissingCreds     = errors.New("kis: missing KIS credentials")
	ErrAPIRejected      = errors.New("kis: broker API rejected request")
	ErrResponseTooLarge = errors.New("kis: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("kis: live mode requires https base URL")
	ErrPayloadInvalid   = errors.New("kis: invalid broker response payload")
)

type SymbolMeta struct {
	Symbol     string
	Board      spec.Board
	StatusCode string
	IsDelisted bool
}

type DualDailyBar struct {
	Bar      timeline.BarPayload
	AdjClose fixed.Int128
}

type DualOHLCVRequest struct {
	Symbol   string
	Board    spec.Board
	FromDate timeline.Date
	ToDate   timeline.Date
}

type clientConfig struct {
	env            spec.Env
	registry       *spec.Registry
	baseURL        string
	appKey         string
	appSecret      string
	accountNo      string
	prodCode       string
	tokenCachePath string
	httpTimeout    time.Duration
	pollInterval   time.Duration
	once           bool
	universe       []spec.InstrumentID
	boards         map[spec.InstrumentID]spec.Board
	bySymbol       map[string]spec.InstrumentID
	provenance     credentialProvenance
}

type Client struct {
	cfg                 clientConfig
	http                *http.Client
	mu                  sync.Mutex
	token               string
	expires             time.Time
	reqMu               sync.Mutex
	lastReq             time.Time
	minInterval         time.Duration
	priorityMinInterval time.Duration
	rateRetryWait       time.Duration
	priorityPending     atomic.Int32
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	return venuehttp.ReadBounded(r, maxBytes, ErrResponseTooLarge)
}

func currentKSTDate() timeline.Date {
	return timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
}

func defaultBaseURL(env spec.Env) string {
	if env == spec.EnvLive {
		return BaseURLLive
	}
	return BaseURLPaper
}

func validateKRXSymbol(symbol string) error {
	if len(symbol) != 6 {
		return fmt.Errorf("kis: invalid KRX symbol %q", symbol)
	}
	for i := 0; i < 6; i++ {
		ch := symbol[i]
		if (ch < '0' || ch > '9') && (ch < 'A' || ch > 'Z') {
			return fmt.Errorf("kis: invalid KRX symbol %q", symbol)
		}
	}
	return nil
}

func parseKISPrice(raw string) (fixed.Int128, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Int128{}, err
	}
	if v < 0 {
		return fixed.Int128{}, fixed.ErrNegative
	}
	return fixed.Int128FromInt(v)
}

func parseKISQty(raw string) (fixed.Int128, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Int128{}, err
	}
	if v < 0 {
		return fixed.Int128{}, fixed.ErrNegative
	}
	return fixed.Int128FromInt(v)
}

func parseKISSignedInt(raw string) (fixed.Int128, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Int128{}, err
	}
	return fixed.Int128FromInt(v)
}

func isKRXBoard(b spec.Board) bool {
	return b == spec.BoardKOSPI || b == spec.BoardKOSDAQ || b == spec.BoardETF
}

func formatVenueOrderID(orgNo, odno string) string {
	org := strings.TrimSpace(orgNo)
	ord := strings.TrimSpace(odno)
	if org == "" {
		return ord
	}
	return org + ":" + ord
}

func splitVenueOrderID(venueOrderID string) (string, string) {
	raw := strings.TrimSpace(venueOrderID)
	if org, ord, ok := strings.Cut(raw, ":"); ok {
		return strings.TrimSpace(org), strings.TrimSpace(ord)
	}
	return "", raw
}

func (c *Client) instrumentIDForSymbol(sym string) spec.InstrumentID {
	s := strings.TrimSpace(sym)
	if id, ok := c.cfg.bySymbol[s]; ok {
		return id
	}
	return spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: s}
}

func newPacedClient(cfg clientConfig) *Client {
	baseTrim := strings.TrimRight(cfg.baseURL, "/")
	if cfg.tokenCachePath == "" && (baseTrim == BaseURLPaper || baseTrim == BaseURLLive) {
		if cacheDir, err := secrets.DefaultCacheDir(); err == nil && cacheDir != "" {
			sum := sha256.Sum256([]byte(baseTrim + "|" + cfg.appKey))
			cfg.tokenCachePath = cacheDir + "/" + fmt.Sprintf("kis_token_%s_%s.json", string(cfg.env), hex.EncodeToString(sum[:6]))
		}
	}
	timeout := cfg.httpTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	var minInterval, prioInterval time.Duration
	rateRetryWait := time.Millisecond
	switch baseTrim {
	case BaseURLPaper:
		minInterval = 250 * time.Millisecond
		prioInterval = 200 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	case BaseURLLive:
		minInterval = 50 * time.Millisecond
		prioInterval = 25 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	}
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout:       timeout,
			CheckRedirect: venuehttp.RefuseRedirects(ErrAPIRejected),
		},
		minInterval:         minInterval,
		priorityMinInterval: prioInterval,
		rateRetryWait:       rateRetryWait,
	}
}
