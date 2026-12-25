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
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	BaseURLLive                   = "https://openapi.koreainvestment.com:9443"
	BaseURLPaper                  = "https://openapivts.koreainvestment.com:29443"
	MaxResponseBytes        int64 = 16 << 20
	maxTokenCacheBytes      int64 = 64 * 1024
	maxTokenExpiresInSec    int64 = 30 * 24 * 3600
	DailyRowFinalAfterClose       = 150 * time.Minute
)

var (
	ErrMissingCreds     = errors.New("kis: missing KIS credentials")
	ErrAPIRejected      = errors.New("kis: broker API rejected request")
	ErrResponseTooLarge = errors.New("kis: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("kis: live mode requires https base URL")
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
	tokenCachePath string
	provenance     credentialProvenance
}

type client struct {
	cfg           clientConfig
	http          *http.Client
	mu            sync.Mutex
	token         string
	expires       time.Time
	reqMu         sync.Mutex
	lastReq       time.Time
	minInterval   time.Duration
	rateRetryWait time.Duration
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	return venuehttp.ReadBounded(r, maxBytes, ErrResponseTooLarge)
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

func isKRXBoard(b spec.Board) bool {
	return b == spec.BoardKOSPI || b == spec.BoardKOSDAQ || b == spec.BoardETF
}

func newPacedClient(cfg clientConfig) *client {
	baseTrim := strings.TrimRight(cfg.baseURL, "/")
	if cfg.tokenCachePath == "" && (baseTrim == BaseURLPaper || baseTrim == BaseURLLive) {
		if cacheDir, err := secrets.DefaultCacheDir(); err == nil && cacheDir != "" {
			sum := sha256.Sum256([]byte(baseTrim + "|" + cfg.appKey))
			cfg.tokenCachePath = cacheDir + "/" + fmt.Sprintf("kis_token_%s_%s.json", string(cfg.env), hex.EncodeToString(sum[:6]))
		}
	}
	var minInterval time.Duration
	rateRetryWait := time.Millisecond
	switch baseTrim {
	case BaseURLPaper:
		minInterval = 650 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	case BaseURLLive:
		minInterval = 100 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	}
	return &client{
		cfg: cfg,
		http: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: venuehttp.RefuseRedirects(ErrAPIRejected),
		},
		minInterval:   minInterval,
		rateRetryWait: rateRetryWait,
	}
}
