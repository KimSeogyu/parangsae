package execution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func testSpecDir(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "spec", "markets")
}

func loadTestRegistry(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry(testSpecDir(t))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func mustInt128(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseInt128(s)
	if err != nil {
		t.Fatalf("ParseInt128(%q): %v", s, err)
	}
	return v
}

func mustInst(t *testing.T, raw string) spec.InstrumentID {
	t.Helper()
	id, err := spec.ParseInstrumentID(raw)
	if err != nil {
		t.Fatalf("ParseInstrumentID(%q): %v", raw, err)
	}
	return id
}

func mustRealm(t *testing.T, raw string) spec.Realm {
	t.Helper()
	r, err := spec.ParseRealm(raw)
	if err != nil {
		t.Fatalf("ParseRealm(%q): %v", raw, err)
	}
	return r
}

type mockExecPort struct {
	mu           sync.Mutex
	meta         VenueMetaSnapshot
	submitted    []SubmitOrderReq
	canceled     []CancelOrderReq
	openOrders   []OrderStatusReport
	unattributed []OrderStatusReport
	orderByCID   map[string]OrderStatusReport
	queryErr     map[string]error
	submitErr    error
	cancelErr    error
	bal          AccountBalanceReport
	positions    []VenuePositionReport
	ledgerEvents []DowntimeLedgerEvent
	nextOID      int
}

func newMockExecPort(reg *spec.Registry, ids []spec.InstrumentID, boards map[spec.InstrumentID]spec.Board) *mockExecPort {
	meta := VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec, len(ids)),
		Tradable: make(map[spec.InstrumentID]bool, len(ids)),
	}
	for _, id := range ids {
		if l, err := reg.ListingAt(id, boards[id], 1_770_000_000_000_000); err == nil {
			meta.Listings[id] = l
			meta.Tradable[id] = true
		}
	}
	return &mockExecPort{
		meta:       meta,
		orderByCID: make(map[string]OrderStatusReport),
		queryErr:   make(map[string]error),
		bal: AccountBalanceReport{
			Cash:           make(map[spec.AssetID]fixed.Int128),
			Unsettled:      make(map[spec.AssetID]fixed.Int128),
			ProjectedTotal: make(map[spec.AssetID]fixed.Int128),
			Marks:          make(map[spec.InstrumentID]MarkReport),
			FX:             make(map[string]FXReport),
		},
	}
}

func (m *mockExecPort) FetchVenueMeta(_ context.Context, ids []spec.InstrumentID) (VenueMetaSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(ids) == 0 {
		return m.meta, nil
	}
	out := VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec, len(ids)),
		Tradable: make(map[spec.InstrumentID]bool, len(ids)),
	}
	for _, id := range ids {
		if l, ok := m.meta.Listings[id]; ok {
			out.Listings[id] = l
			out.Tradable[id] = m.meta.Tradable[id]
		}
	}
	return out, nil
}

func (m *mockExecPort) SubmitOrder(_ context.Context, req SubmitOrderReq) (SubmitOrderResp, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.submitted = append(m.submitted, req)
	if m.submitErr != nil {
		return SubmitOrderResp{}, m.submitErr
	}
	m.nextOID++
	oid := "OID-" + string(rune('0'+m.nextOID))
	return SubmitOrderResp{VenueOrderID: oid, AcceptedAtUs: 1_770_000_000_000_000}, nil
}

func (m *mockExecPort) CancelOrder(_ context.Context, req CancelOrderReq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.canceled = append(m.canceled, req)
	return m.cancelErr
}

func (m *mockExecPort) QueryOrder(_ context.Context, req QueryOrderReq) (OrderStatusReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err, ok := m.queryErr[req.ClientOrderID]; ok {
		return OrderStatusReport{}, err
	}
	if rep, ok := m.orderByCID[req.ClientOrderID]; ok {
		return rep, nil
	}
	return OrderStatusReport{}, ErrOrderNotFound
}

func (m *mockExecPort) QueryOpenOrders(_ context.Context, _ []spec.InstrumentID) ([]OrderStatusReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]OrderStatusReport(nil), m.openOrders...), nil
}

func (m *mockExecPort) QueryUnattributedOrders(_ context.Context, _, _ int64) ([]OrderStatusReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]OrderStatusReport(nil), m.unattributed...), nil
}

func (m *mockExecPort) QueryAccountState(_ context.Context, _ []spec.InstrumentID) (AccountBalanceReport, []VenuePositionReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bal, append([]VenuePositionReport(nil), m.positions...), nil
}

func (m *mockExecPort) QueryDowntimeLedgerEvents(_ context.Context, _, _ int64) ([]DowntimeLedgerEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]DowntimeLedgerEvent(nil), m.ledgerEvents...), nil
}

type mockSignedPort struct {
	mu          sync.Mutex
	nonces      []uint64
	lastDeadMs  int64
	broadcasted []SignedTx
}

func (s *mockSignedPort) PrepareAndSignOrder(req SubmitOrderReq) (SignedTx, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nonces = append(s.nonces, req.Nonce)
	return SignedTx{ClientOrderID: req.ClientOrderID, Nonce: req.Nonce, ExpiresAfterMs: 5000}, nil
}

func (s *mockSignedPort) PrepareAndSignCancel(req CancelOrderReq) (SignedTx, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nonces = append(s.nonces, req.Nonce)
	return SignedTx{ClientOrderID: req.ClientOrderID, Nonce: req.Nonce}, nil
}

func (s *mockSignedPort) PrepareAndSignScheduleCancel(nonce, deadlineMs uint64) (SignedTx, error) {
	return SignedTx{Nonce: nonce, ExpiresAfterMs: deadlineMs}, nil
}

func (s *mockSignedPort) BroadcastSigned(_ context.Context, tx SignedTx) (SubmitOrderResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broadcasted = append(s.broadcasted, tx)
	return SubmitOrderResp{VenueOrderID: "SIGNED-" + tx.ClientOrderID}, nil
}

func (s *mockSignedPort) ScheduleCancel(_ context.Context, _ []spec.InstrumentID, countdownMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastDeadMs = countdownMs
	return nil
}

type mockFeedSource struct {
	backfill []FeedEvent
	stream   []FeedEvent
}

func (f *mockFeedSource) BackfillRange(_ context.Context, _ map[spec.InstrumentID]map[timeline.FactKind]int64, _ int64) ([]FeedEvent, error) {
	return append([]FeedEvent(nil), f.backfill...), nil
}

func (f *mockFeedSource) Stream(_ context.Context) (<-chan FeedEvent, <-chan error) {
	ch := make(chan FeedEvent, len(f.stream))
	for _, ev := range f.stream {
		ch <- ev
	}
	close(ch)
	errCh := make(chan error)
	close(errCh)
	return ch, errCh
}

type mockAlertSink struct {
	mu     sync.Mutex
	events []AlertEvent
}

func (a *mockAlertSink) NotifyAlert(_ context.Context, ev AlertEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, ev)
	return nil
}

type intentScriptStrategy struct {
	onDecision func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error)
	specJSON   string
	emitted    bool
}

func (s *intentScriptStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *intentScriptStrategy) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.onDecision != nil {
		return s.onDecision(availUs, view)
	}
	return nil, nil
}

func (s *intentScriptStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *intentScriptStrategy) Ready() bool           { return true }
func (s *intentScriptStrategy) CanonicalSpec() string { return s.specJSON }
func (s *intentScriptStrategy) Snapshot() ([]byte, error) {
	return json.Marshal(struct {
		Emitted bool `json:"emitted"`
	}{Emitted: s.emitted})
}
func (s *intentScriptStrategy) Restore(data []byte) error {
	var st struct {
		Emitted bool `json:"emitted"`
	}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &st)
	}
	s.emitted = st.Emitted
	return nil
}

func writeTestSleevesConfig(t *testing.T, doc SleevesConfigDoc) string {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal sleeves config: %v", err)
	}
	p := filepath.Join(t.TempDir(), "sleeves.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatalf("write sleeves config: %v", err)
	}
	return p
}
