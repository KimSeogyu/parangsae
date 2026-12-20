# internal/ingest/opendart

## Overview
OpenDART (`opendart.fss.or.kr`) disclosure filing list/document client and pure-Go stdlib-only CP949/EUC-KR XML-to-plaintext decoder with atomic ZIP caching and API key error scrubbing.

## Interface
- `type ListResp struct` (`[client.go:ListResp]`): JSON envelope for `/api/list.json` (`Status`, `Message`, `PageNo`, `PageCount`, `TotalCount`, `TotalPage`, `List`).
- `type ListItem struct` (`[client.go:ListItem]`): Single disclosure filing metadata entry (`CorpCls`, `CorpName`, `CorpCode`, `StockCode`, `ReportNm`, `RceptNo`, `FlrNm`, `RceptDt`, `Rm`).
- `type Client struct` (`[client.go:Client]`): OpenDART HTTP client encapsulating `baseURL`, TLS-configured `*http.Client`, and API key.
- `func CredentialRequirements() []secrets.Requirement` (`[client.go:CredentialRequirements]`): Declares the `"api_key"` credential requirement satisfied by `OPENDART_API_KEY` or `DART_API_KEY`.
- `func CredentialStatus(store *secrets.Store) []secrets.FieldStatus` (`[client.go:CredentialStatus]`): Reports non-secret credential presence status from `store`.
- `func LoadKey() (string, error)` (`[client.go:LoadKey]`) and `func LoadKeyFromStore(store *secrets.Store) (string, error)` (`[client.go:LoadKeyFromStore]`): Resolve the OpenDART API key from `secrets.Store` with fallback key files under `~/.config/parangsae/opendart.key` and `~/.config/kr-event/opendart.key`.
- `func NewHTTPClient(timeout time.Duration) *http.Client` (`[client.go:NewHTTPClient]`): Constructs an `*http.Client` enforcing TLS 1.2+ and an explicit 8-cipher-suite list compatible with `opendart.fss.or.kr`.
- `func New(key string, baseURL string) *Client` (`[client.go:New]`): Constructs a `Client` defaulting empty `baseURL` to `"https://opendart.fss.or.kr"`, trimming trailing `"/"`, and setting a `25s` timeout.
- `func (c *Client) FetchListPage(ctx context.Context, bgnDe, endDe, detailTy string, page int) (*ListResp, error)` (`[client.go:(*Client).FetchListPage]`): Queries one 100-item page of `/api/list.json`.
- `func (c *Client) FetchListRange(ctx context.Context, fromDate, toDate timeline.Date, detailTy string) ([]ListItem, error)` (`[client.go:(*Client).FetchListRange]`): Fetches, chunks, paginates, and deduplicates disclosure metadata across `[fromDate, toDate]`.
- `func (c *Client) FetchDocumentZipCached(ctx context.Context, rceptNo, cacheDir string) (string, error)` (`[client.go:(*Client).FetchDocumentZipCached]`): Returns a validated `<cacheDir>/<rceptNo>.zip` path, downloading `/api/document.xml` and persisting atomically on cache miss or invalid cached bytes.
- `func DecodeCP949(raw []byte) string` (`[cp949.go:DecodeCP949]`): Decodes CP949/EUC-KR bytes into UTF-8 using the built-in 23,940-slot lookup table (`[cp949_table.go:cp949Table]`) with zero external dependencies or `os/exec`.
- `func DecodeKoreanXML(raw []byte) string` (`[cp949.go:DecodeKoreanXML]`): Returns `raw` as UTF-8 if valid UTF-8 without an `euc-kr`/`ks_c_5601`/`cp949` declaration in the first 512 bytes, and otherwise decodes via `DecodeCP949`.
- `func ReadZipPlainText(zipPath string) (string, error)` (`[cp949.go:ReadZipPlainText]`): Opens `zipPath`, selects the entry with greatest `UncompressedSize64`, and normalizes its XML via `NormalizeXMLToText`.
- `func NormalizeXMLToText(raw []byte) string` (`[cp949.go:NormalizeXMLToText]`): Decodes Korean XML, expands `&cr;`, `&nbsp;`, and `&amp;`, strips XML tags with space separation, and collapses ASCII/ideographic whitespace.
- `func IsValidZipBytes(b []byte) bool` (`[cp949.go:IsValidZipBytes]`): Reports whether `b` parses as a valid non-empty ZIP archive (`len(r.File) > 0`).

## Invariants
- Credential redaction: `(c *Client).scrub` replaces all occurrences of non-empty `c.key` with `"[REDACTED]"` across every HTTP/API validation error returned by `FetchListPage` and `FetchDocumentZipCached` (leaving only local `forward.WriteFileAtomic` filesystem errors unscrubbed) (`[client.go:(*Client).scrub]`, `[client.go:(*Client).FetchListPage]`, `[client.go:(*Client).FetchDocumentZipCached]`).
- OpenDART status handling: `FetchListPage` sends `page_count=100`, maps status `"013"` (no results) to an empty non-nil `[]ListItem{}` with `TotalPage = 0` without error, rejects any other non-empty status `!= "000"`, and guarantees `out.List != nil` on success (`[client.go:(*Client).FetchListPage]`).
- Range chunking and deduplication: `FetchListRange` rejects zero dates or `fromDate.After(toDate)`, splits ranges into inclusive windows of at most 89 days (`cur` through `cur.AddDays(88)` clamped to `toDate`) to respect OpenDART's 3-month query limit, paginates until `page >= resp.TotalPage || len(resp.List) == 0`, and deduplicates non-empty `RceptNo` values in first-seen order (`[client.go:(*Client).FetchListRange]`).
- ZIP cache integrity: `FetchDocumentZipCached` requires `IsValidZipBytes` on both cached files and freshly fetched HTTP `200` bodies before returning or persisting, preventing XML error bodies from polluting the cache (`[client.go:(*Client).FetchDocumentZipCached]`, `[cp949.go:IsValidZipBytes]`).
- Bounds-safe stdlib CP949 decoding: `DecodeCP949` indexes `cp949Table` (`[23940]uint16`) via `int(b-0x81)*190 + int(t-0x41)` only for `0x81 <= b <= 0xFE` and `0x41 <= t <= 0xFE` (`t != 0x7F`, max index `23939`), emitting `utf8.RuneError` and advancing one byte on unmapped (`0`) or malformed sequences (`[cp949.go:DecodeCP949]`, `[cp949_table.go:cp949Table]`).
- Zero floats and zero subprocesses: all operations are stdlib-only without `float32`/`float64`, `unsafe`, or `os/exec`.

## Side Effects
- Environment & secret resolution: `LoadKey` invokes `secrets.Load()`, and `LoadKeyFromStore` falls back to reading `~/.config/parangsae/opendart.key` or `~/.config/kr-event/opendart.key` via `os.UserHomeDir` and `os.ReadFile` (`[client.go:LoadKey]`, `[client.go:LoadKeyFromStore]`).
- Network (`net`): `FetchListPage`, `FetchListRange`, and `FetchDocumentZipCached` perform outbound HTTPS `GET` calls to `<baseURL>/api/list.json` and `<baseURL>/api/document.xml` using TLS 1.2+ (`[client.go:NewHTTPClient]`, `[client.go:(*Client).FetchListPage]`, `[client.go:(*Client).FetchDocumentZipCached]`).
- Filesystem (`fs_write` & reads): `FetchDocumentZipCached` reads `<cacheDir>/<rceptNo>.zip` and atomically writes validated ZIP bytes with mode `0600` via `forward.WriteFileAtomic`; `ReadZipPlainText` reads ZIP archives from disk via `zip.OpenReader` (`[client.go:(*Client).FetchDocumentZipCached]`, `[cp949.go:ReadZipPlainText]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
