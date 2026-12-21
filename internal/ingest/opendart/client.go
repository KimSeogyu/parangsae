package opendart

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"parangsae/internal/forward"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

const (
	MaxJSONResponseBytes    int64 = 16 << 20
	MaxZipDownloadBytes     int64 = 32 << 20
	MaxZipUncompressedBytes int64 = 64 << 20
	maxListPages            int   = 100
)

var (
	ErrInvalidRceptNo   = errors.New("opendart: rcept_no must be 14 ASCII digits")
	ErrInvalidCorpCode  = errors.New("opendart: corp_code must be 8 ASCII digits")
	ErrInvalidKRXSymbol = errors.New("opendart: symbol must be 6 uppercase alphanumeric chars")
	ErrResponseTooLarge = errors.New("opendart: payload exceeds size limit")
	ErrDocumentNotFound = errors.New("opendart: document xml not found")
)

func ValidateRceptNo(rceptNo string) error {
	if len(rceptNo) != 14 {
		return fmt.Errorf("%w: %q", ErrInvalidRceptNo, rceptNo)
	}
	for i := 0; i < 14; i++ {
		if rceptNo[i] < '0' || rceptNo[i] > '9' {
			return fmt.Errorf("%w: %q", ErrInvalidRceptNo, rceptNo)
		}
	}
	return nil
}

func ValidateCorpCode(corpCode string) error {
	if len(corpCode) != 8 {
		return fmt.Errorf("%w: %q", ErrInvalidCorpCode, corpCode)
	}
	for i := 0; i < 8; i++ {
		if corpCode[i] < '0' || corpCode[i] > '9' {
			return fmt.Errorf("%w: %q", ErrInvalidCorpCode, corpCode)
		}
	}
	return nil
}

func ValidateKRXSymbol(symbol string) error {
	if len(symbol) != 6 {
		return fmt.Errorf("%w: %q", ErrInvalidKRXSymbol, symbol)
	}
	for i := 0; i < 6; i++ {
		ch := symbol[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'A' && ch <= 'Z')) {
			return fmt.Errorf("%w: %q", ErrInvalidKRXSymbol, symbol)
		}
	}
	return nil
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	lr := io.LimitReader(r, maxBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

type ListResp struct {
	Status     string     `json:"status"`
	Message    string     `json:"message"`
	PageNo     int        `json:"page_no"`
	PageCount  int        `json:"page_count"`
	TotalCount int        `json:"total_count"`
	TotalPage  int        `json:"total_page"`
	List       []ListItem `json:"list"`
}

type ListItem struct {
	CorpCls   string `json:"corp_cls"`
	CorpName  string `json:"corp_name"`
	CorpCode  string `json:"corp_code"`
	StockCode string `json:"stock_code"`
	ReportNm  string `json:"report_nm"`
	RceptNo   string `json:"rcept_no"`
	FlrNm     string `json:"flr_nm"`
	RceptDt   string `json:"rcept_dt"`
	Rm        string `json:"rm"`
}

type Client struct {
	baseURL string
	http    *http.Client
	key     string
}

func CredentialRequirements() []secrets.Requirement {
	return []secrets.Requirement{
		{Label: "api_key", Names: []string{"OPENDART_API_KEY", "DART_API_KEY"}},
	}
}

func CredentialStatus(store *secrets.Store) []secrets.FieldStatus {
	return store.Inspect(CredentialRequirements())
}

func LoadKey() (string, error) {
	return LoadKeyFromStore(secrets.Load())
}

func LoadKeyFromStore(store *secrets.Store) (string, error) {
	resolved, resolveErr := store.Resolve(CredentialRequirements())
	if resolveErr != nil {
		return "", fmt.Errorf("opendart: %w", resolveErr)
	}
	return resolved["api_key"], nil
}

func NewHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			CipherSuites: []uint16{
				tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_RSA_WITH_AES_128_CBC_SHA,
				tls.TLS_RSA_WITH_AES_256_CBC_SHA,
			},
		},
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}

func New(key string, baseURL string) *Client {
	if baseURL == "" {
		baseURL = "https://opendart.fss.or.kr"
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    NewHTTPClient(25 * time.Second),
		key:     key,
	}
}

type scrubbedError struct {
	msg   string
	cause error
}

func (e scrubbedError) Error() string { return e.msg }

func (e scrubbedError) Is(target error) bool {
	if target == nil {
		return false
	}
	return errors.Is(e.cause, target)
}

func lowerPercentHex(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			sb.WriteByte('%')
			sb.WriteByte(toLowerASCII(s[i+1]))
			sb.WriteByte(toLowerASCII(s[i+2]))
			i += 2
			continue
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func (c *Client) redact(msg string) string {
	if c.key == "" || msg == "" {
		return msg
	}
	qEsc := url.QueryEscape(c.key)
	pEsc := url.PathEscape(c.key)
	variants := []string{
		c.key,
		qEsc,
		lowerPercentHex(qEsc),
		pEsc,
		lowerPercentHex(pEsc),
	}
	out := msg
	for _, v := range variants {
		if v != "" {
			out = strings.ReplaceAll(out, v, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) scrub(err error) error {
	if err == nil || c.key == "" {
		return err
	}
	return scrubbedError{
		msg:   c.redact(err.Error()),
		cause: err,
	}
}

func (c *Client) getBounded(ctx context.Context, path string, q url.Values, maxBytes int64) (int, []byte, error) {
	u := c.baseURL + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, maxBytes)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	return resp.StatusCode, body, nil
}

func (c *Client) FetchListPage(ctx context.Context, bgnDe, endDe, detailTy string, page int) (*ListResp, error) {
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("bgn_de", bgnDe)
	q.Set("end_de", endDe)
	if detailTy != "" {
		q.Set("pblntf_detail_ty", detailTy)
	}
	q.Set("last_reprt_at", "N")
	q.Set("page_no", fmt.Sprintf("%d", page))
	q.Set("page_count", "100")
	statusCode, body, err := c.getBounded(ctx, "/api/list.json", q, MaxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK {
		return nil, c.scrub(fmt.Errorf("opendart list status=%d", statusCode))
	}
	var out ListResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, c.scrub(err)
	}
	if out.Status == "013" {
		out.List = []ListItem{}
		out.TotalPage = 0
		return &out, nil
	}
	if out.Status != "" && out.Status != "000" {
		return nil, c.scrub(fmt.Errorf("opendart: status=%s message=%s", out.Status, out.Message))
	}
	if out.List == nil {
		out.List = []ListItem{}
	}
	return &out, nil
}

func (c *Client) FetchListRange(ctx context.Context, fromDate, toDate timeline.Date, detailTy string) ([]ListItem, error) {
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, fmt.Errorf("opendart: invalid date range %s..%s", fromDate.ISO(), toDate.ISO())
	}
	all := make([]ListItem, 0)
	seen := make(map[string]bool)
	for cur := fromDate; !cur.After(toDate); {
		chunkEnd := cur.AddDays(88)
		if chunkEnd.After(toDate) {
			chunkEnd = toDate
		}
		seenRcept := make(map[string]bool)
		for page := 1; ; page++ {
			resp, err := c.FetchListPage(ctx, cur.Compact(), chunkEnd.Compact(), detailTy, page)
			if err != nil {
				return nil, err
			}
			if len(resp.List) == 0 {
				break
			}
			addedUnseen := 0
			for _, item := range resp.List {
				rcept := strings.TrimSpace(item.RceptNo)
				if rcept != "" {
					if seenRcept[rcept] {
						continue
					}
					seenRcept[rcept] = true
					addedUnseen++
					if seen[rcept] {
						continue
					}
					seen[rcept] = true
				}
				all = append(all, item)
			}
			if page > 1 && addedUnseen == 0 {
				break
			}
			if page >= resp.TotalPage {
				break
			}
			if page >= maxListPages {
				return nil, c.scrub(fmt.Errorf("opendart: list pagination exceeded %d pages (total_page=%d)", maxListPages, resp.TotalPage))
			}
		}
		cur = chunkEnd.AddDays(1)
	}
	return all, nil
}

func (c *Client) FetchDocumentZipCached(ctx context.Context, rceptNo, cacheDir string) (string, error) {
	if err := ValidateRceptNo(rceptNo); err != nil {
		return "", err
	}
	dst := filepath.Join(cacheDir, rceptNo+".zip")
	if info, err := os.Stat(dst); err == nil && info.Mode().IsRegular() && info.Size() <= MaxZipDownloadBytes {
		if b, err := os.ReadFile(dst); err == nil && IsValidZipBytes(b) {
			return dst, nil
		}
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("rcept_no", rceptNo)
	statusCode, body, err := c.getBounded(ctx, "/api/document.xml", q, MaxZipDownloadBytes)
	if err != nil {
		return "", err
	}
	if statusCode == http.StatusOK && !IsValidZipBytes(body) && bytes.Contains(body, []byte("<status>014</status>")) {
		return "", fmt.Errorf("%w: %s", ErrDocumentNotFound, rceptNo)
	}
	if statusCode != http.StatusOK || !IsValidZipBytes(body) {
		return "", c.scrub(fmt.Errorf("opendart document %s invalid zip (status=%d len=%d)", rceptNo, statusCode, len(body)))
	}
	if err := forward.WriteFileAtomic(dst, body, 0o600); err != nil {
		return "", c.scrub(err)
	}
	return dst, nil
}
