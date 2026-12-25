package execution

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

const (
	walMagic       = "PARANGSAE_WAL_V2"
	walMagicGroup  = "PARANGSAE_GROUP_WAL_V2"
	walSchemaVer   = 2
	maxWALLineSize = 8 * 1024 * 1024
)

var castagnoliTable = crc32.MakeTable(crc32.Castagnoli)

type WALSleeveHeader struct {
	StrategyID          string `json:"strategy_id"`
	CanonicalSpecSHA256 string `json:"canonical_spec_sha256"`
	StrategyCodeSHA256  string `json:"strategy_code_sha256"`
}

type WALHeader struct {
	Magic               string                     `json:"magic"`
	SchemaVersion       int                        `json:"schema_version"`
	Env                 spec.Env                   `json:"env"`
	Venue               spec.VenueID               `json:"venue,omitempty"`
	Account             string                     `json:"account,omitempty"`
	HedgeGroupID        string                     `json:"hedge_group_id,omitempty"`
	BaseSeq             uint64                     `json:"base_seq"`
	StrategyID          string                     `json:"strategy_id,omitempty"`
	CanonicalSpecSHA256 string                     `json:"canonical_spec_sha256,omitempty"`
	StrategyCodeSHA256  string                     `json:"strategy_code_sha256,omitempty"`
	Sleeves             map[string]WALSleeveHeader `json:"sleeves,omitempty"`
}

type WALRecord struct {
	WALSeq      uint64                   `json:"wal_seq"`
	IngestSeq   uint64                   `json:"ingest_seq"`
	TsUtcUs     int64                    `json:"ts_utc_us"`
	Kind        string                   `json:"kind"`
	Correlation spec.CorrelationEnvelope `json:"correlation"`
	StateBefore string                   `json:"state_before"`
	StateAfter  string                   `json:"state_after"`
	PayloadJSON json.RawMessage          `json:"payload_json"`
	CRC32C      uint32                   `json:"crc32c"`
}

func ComputeWALRecordCRC32C(rec WALRecord) (uint32, error) {
	rec.CRC32C = 0
	if len(rec.PayloadJSON) == 0 {
		rec.PayloadJSON = json.RawMessage("{}")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	canon, ok := forward.CanonicalJSONBytes(raw)
	if !ok {
		return 0, fmt.Errorf("%w: canonicalize record", ErrCorruptWAL)
	}
	return crc32.Checksum(canon, castagnoliTable), nil
}

func validateWALHeader(h WALHeader) error {
	if h.SchemaVersion != walSchemaVer {
		return UsageError(fmt.Sprintf("invalid WAL header version=%d", h.SchemaVersion))
	}
	if h.Magic == walMagicGroup {
		if !h.Env.Valid() || !isSafeGroupID(h.HedgeGroupID) || h.Venue != "" || h.Account != "" {
			return UsageError(fmt.Sprintf("invalid group WAL header env=%q group=%q", h.Env, h.HedgeGroupID))
		}
		return nil
	}
	if h.Magic != walMagic {
		return UsageError(fmt.Sprintf("invalid WAL header magic=%q", h.Magic))
	}
	r := spec.Realm{Env: h.Env, VenueID: h.Venue, AccountID: h.Account}
	if err := r.Validate(); err != nil {
		return UsageError(fmt.Sprintf("invalid WAL header realm: %v", err))
	}
	return nil
}

type FramedLog struct {
	path         string
	file         *os.File
	bw           *bufio.Writer
	header       WALHeader
	defaultRealm spec.Realm
	lastSeq      uint64
	bytesSize    int64
	records      int
}

func CreateFramedLog(path string, hdr WALHeader) (*FramedLog, error) {
	if hdr.Magic != walMagicGroup {
		hdr.Magic = walMagic
	}
	hdr.SchemaVersion = walSchemaVer
	if err := validateWALHeader(hdr); err != nil {
		return nil, err
	}
	b, err := json.Marshal(hdr)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if err := forward.WriteFileAtomic(path, b, 0o600, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &FramedLog{
		path: path, file: f, bw: bufio.NewWriterSize(f, 64*1024),
		header: hdr, lastSeq: hdr.BaseSeq, bytesSize: int64(len(b)),
	}, nil
}

func OpenFramedLog(path string) (*FramedLog, []WALRecord, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, err
	}
	res, err := scanFramedLogFile(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if info.Size() != res.ValidOffset {
		if err := f.Truncate(res.ValidOffset); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
		_ = f.Sync()
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	lastSeq := res.Header.BaseSeq
	if len(res.Records) > 0 {
		lastSeq = res.Records[len(res.Records)-1].WALSeq
	}
	return &FramedLog{
		path: path, file: f, bw: bufio.NewWriterSize(f, 64*1024),
		header: res.Header, lastSeq: lastSeq, bytesSize: res.ValidOffset, records: len(res.Records),
	}, res.Records, nil
}

func (l *FramedLog) SetDefaultCorrelationRealm(r spec.Realm) {
	if l != nil {
		l.defaultRealm = r
	}
}

func (l *FramedLog) Header() WALHeader { return l.header }
func (l *FramedLog) Path() string      { return l.path }
func (l *FramedLog) BaseSeq() uint64   { return l.header.BaseSeq }
func (l *FramedLog) LastSeq() uint64   { return l.lastSeq }
func (l *FramedLog) BytesSize() int64  { return l.bytesSize }
func (l *FramedLog) RecordCount() int  { return l.records }

func (l *FramedLog) Append(rec WALRecord) (WALRecord, error) {
	if len(rec.PayloadJSON) == 0 {
		rec.PayloadJSON = json.RawMessage("{}")
	}
	if rec.Correlation.Realm == (spec.Realm{}) {
		if l.header.Magic == walMagicGroup {
			rec.Correlation.Realm = l.defaultRealm
		} else {
			rec.Correlation.Realm = spec.Realm{Env: l.header.Env, VenueID: l.header.Venue, AccountID: l.header.Account}
		}
	}
	if rec.Correlation.Realm == (spec.Realm{}) {
		return WALRecord{}, fmt.Errorf("%w: missing correlation realm in WAL record", ErrCorruptWAL)
	}
	if rec.WALSeq == 0 {
		rec.WALSeq = l.lastSeq + 1
	} else if rec.WALSeq != l.lastSeq+1 {
		return WALRecord{}, fmt.Errorf("%w: non-monotonic wal_seq %d (want %d)", ErrCorruptWAL, rec.WALSeq, l.lastSeq+1)
	}
	crc, err := ComputeWALRecordCRC32C(rec)
	if err != nil {
		return WALRecord{}, err
	}
	rec.CRC32C = crc
	b, err := json.Marshal(rec)
	if err != nil {
		return WALRecord{}, err
	}
	b = append(b, '\n')
	if _, err := l.bw.Write(b); err != nil {
		return WALRecord{}, err
	}
	l.lastSeq = rec.WALSeq
	l.bytesSize += int64(len(b))
	l.records++
	return rec, nil
}

func (l *FramedLog) FlushAndSync() error {
	if err := l.bw.Flush(); err != nil {
		return err
	}
	return l.file.Sync()
}

func (l *FramedLog) AppendAndSync(rec WALRecord) (WALRecord, error) {
	out, err := l.Append(rec)
	if err != nil {
		return WALRecord{}, err
	}
	if err := l.FlushAndSync(); err != nil {
		return WALRecord{}, err
	}
	return out, nil
}

func (l *FramedLog) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	errFlush := l.bw.Flush()
	errSync := l.file.Sync()
	errClose := l.file.Close()
	l.file = nil
	return errors.Join(errFlush, errSync, errClose)
}
