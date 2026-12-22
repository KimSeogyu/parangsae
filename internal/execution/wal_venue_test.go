package execution

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func openVenueWAL(t *testing.T, path string) *WAL {
	t.Helper()
	w, err := OpenWAL(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func TestWALKeepsTheVenueItWasFirstBoundTo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	w := openVenueWAL(t, path)
	if err := w.BindVenue("sim"); err != nil {
		t.Fatal(err)
	}
	if err := w.Append(WALRecord{Kind: "HALT", TimestampUs: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	again := openVenueWAL(t, path)
	if err := again.BindVenue("sim"); err != nil {
		t.Fatalf("the same venue must be accepted after a restart: %v", err)
	}
	for _, other := range []string{"", "other"} {
		if err := again.BindVenue(other); !errors.Is(err, ErrWALVenue) {
			t.Fatalf("venue %q must be refused, got %v", other, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("checking the venue changed the file")
	}
	if g, err := NewGuardedExecutor(&scriptedPort{mode: ModePaper}, LiveSafetyFlags{Mode: ModePaper}, again); err != nil || !g.IsHalted() {
		t.Fatalf("a bound WAL must replay like any other: %v", err)
	}
}

func TestWALWithRecordsButNoVenueCannotBeBoundLater(t *testing.T) {
	w := openVenueWAL(t, filepath.Join(t.TempDir(), "orders.wal.jsonl"))
	if err := w.BindVenue(""); err != nil {
		t.Fatalf("a new WAL needs no venue: %v", err)
	}
	if err := w.Append(WALRecord{Kind: "HALT", TimestampUs: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.BindVenue("sim"); !errors.Is(err, ErrWALVenue) {
		t.Fatalf("a used WAL without a venue must not be adopted, got %v", err)
	}
	if err := w.BindVenue(""); err != nil {
		t.Fatal(err)
	}
}

func TestWALRejectsAMisplacedOrEmptyVenueRecord(t *testing.T) {
	for name, body := range map[string]string{
		"after another record": "{\"kind\":\"HALT\",\"ts_us\":1}\n{\"kind\":\"VENUE\",\"venue\":\"sim\"}\n",
		"no name":              "{\"kind\":\"VENUE\"}\n",
		"padded name":          "{\"kind\":\"VENUE\",\"venue\":\" sim\"}\n",
	} {
		path := filepath.Join(t.TempDir(), "orders.wal.jsonl")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenWAL(path); !errors.Is(err, ErrCorruptWAL) {
			t.Fatalf("%s: want ErrCorruptWAL, got %v", name, err)
		}
	}
}
