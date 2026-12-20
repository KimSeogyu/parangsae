package opendart

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"parangsae/internal/forward"
)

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

func parseSecretsEnv(path string) map[string]string {
	out := make(map[string]string)
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

func LoadKey() (string, error) {
	for _, envName := range []string{"OPENDART_API_KEY", "DART_API_KEY"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	envMap := parseSecretsEnv(filepath.Join(home, ".config", "parangsae", "secrets.env"))
	for _, envName := range []string{"OPENDART_API_KEY", "DART_API_KEY"} {
		if v := envMap[envName]; v != "" {
			return v, nil
		}
	}
	candidates := []string{
		filepath.Join(home, ".config", "parangsae", "opendart.key"),
		filepath.Join(home, ".config", "kr-event", "opendart.key"),
	}
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err == nil {
			if k := strings.TrimSpace(string(b)); k != "" {
				return k, nil
			}
		}
	}
	return "", fmt.Errorf("opendart: API key not found in env or ~/.config/parangsae/secrets.env")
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

func (c *Client) scrub(err error) error {
	if err == nil || c.key == "" {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), c.key, "[REDACTED]"))
}

func (c *Client) FetchListPage(ctx context.Context, bgnDe, endDe, detailTy string, page int) (*ListResp, error) {
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("bgn_de", bgnDe)
	q.Set("end_de", endDe)
	if detailTy != "" {
		q.Set("pblntf_detail_ty", detailTy)
	}
	q.Set("page_no", fmt.Sprintf("%d", page))
	q.Set("page_count", "100")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/list.json?"+q.Encode(), nil)
	if err != nil {
		return nil, c.scrub(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.scrub(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, c.scrub(err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, c.scrub(fmt.Errorf("opendart list status=%d", resp.StatusCode))
	}
	var out ListResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, c.scrub(err)
	}
	return &out, nil
}

func (c *Client) FetchDocumentZipCached(ctx context.Context, rceptNo, cacheDir string) (string, error) {
	dst := filepath.Join(cacheDir, rceptNo+".zip")
	if b, err := os.ReadFile(dst); err == nil && IsValidZipBytes(b) {
		return dst, nil
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("rcept_no", rceptNo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/document.xml?"+q.Encode(), nil)
	if err != nil {
		return "", c.scrub(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.scrub(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", c.scrub(err)
	}
	if resp.StatusCode != http.StatusOK || !IsValidZipBytes(body) {
		return "", c.scrub(fmt.Errorf("opendart document %s invalid zip (status=%d len=%d)", rceptNo, resp.StatusCode, len(body)))
	}
	if err := forward.WriteFileAtomic(dst, body, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}
