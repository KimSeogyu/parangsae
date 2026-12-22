package execution

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const tornWALRecord = "{\"kind\":\"PRE_SUBMIT\",\"client_order_id\":\"abc"

func venueWALPath(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func walBody(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestVenueWALKeepsTheVenueItWasCreatedFor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sim")
	path := filepath.Join(dir, "orders.wal.jsonl")
	w, err := OpenVenueWAL(path, "sim")
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || walBody(t, path) != "{\"kind\":\"VENUE\",\"venue\":\"sim\"}\n" {
		t.Fatalf("a new venue WAL must be one file that names its venue: %v %v %q", entries, err, walBody(t, path))
	}
	if _, err := OpenVenueWAL(path, "sim"); !errors.Is(err, ErrWALLocked) {
		t.Fatalf("a second opener must get ErrWALLocked, got %v", err)
	}
	if err := w.Append(WALRecord{Kind: "HALT", TimestampUs: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	before := walBody(t, path)
	if _, err := OpenWAL(path); !errors.Is(err, ErrWALVenue) {
		t.Fatalf("a WAL with a venue must not open without one, got %v", err)
	}
	if _, err := OpenVenueWAL(path, "other"); !errors.Is(err, ErrWALVenue) {
		t.Fatalf("another venue must be refused, got %v", err)
	}
	again, err := OpenVenueWAL(path, "sim")
	if err != nil {
		t.Fatalf("the same venue must be accepted after a restart: %v", err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if after := walBody(t, path); after != before {
		t.Fatalf("opening changed the file from %q to %q", before, after)
	}
	if g, err := NewGuardedExecutor(&scriptedPort{mode: ModePaper}, LiveSafetyFlags{Mode: ModePaper}, again); err != nil || !g.IsHalted() {
		t.Fatalf("a WAL with a venue must replay like any other: %v", err)
	}
}

func TestVenueWALNeverTakesOverAFileItDidNotCreate(t *testing.T) {
	const halt = "{\"kind\":\"HALT\",\"ts_us\":1}\n"
	for name, body := range map[string]string{
		"empty":                  "",
		"blank line":             "\n",
		"records":                halt,
		"records and a torn end": halt + tornWALRecord,
		"only a torn record":     tornWALRecord,
		"a torn VENUE record":    "{\"kind\":\"VENUE\",\"venue\":\"sim\"",
		"a corrupt last line":    halt + "{broken}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := venueWALPath(t, body)
			if _, err := OpenVenueWAL(path, "sim"); !errors.Is(err, ErrWALVenue) {
				t.Fatalf("want ErrWALVenue, got %v", err)
			}
			if after := walBody(t, path); after != body {
				t.Fatalf("the refused open changed the file from %q to %q", body, after)
			}
			w, err := OpenWAL(path)
			if err != nil {
				t.Fatalf("its owner can no longer open it: %v", err)
			}
			_ = w.Close()
		})
	}
}

func TestARefusedOpenKeepsTheTornTailForTheOwner(t *testing.T) {
	const body = "{\"kind\":\"VENUE\",\"venue\":\"sim\"}\n" + tornWALRecord
	path := venueWALPath(t, body)
	if _, err := OpenWAL(path); !errors.Is(err, ErrWALVenue) {
		t.Fatalf("want ErrWALVenue, got %v", err)
	}
	if after := walBody(t, path); after != body {
		t.Fatalf("the refused open changed the file to %q", after)
	}
	w, err := OpenVenueWAL(path, "sim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if !w.HadTornTail() || walBody(t, path) != body[:len(body)-len(tornWALRecord)] {
		t.Fatalf("the owner must see and cut the torn tail: torn=%v body=%q", w.HadTornTail(), walBody(t, path))
	}
}

func TestVenueWALNeedsAVenueAndAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	for _, venue := range []string{"", " sim"} {
		if _, err := OpenVenueWAL(path, venue); !errors.Is(err, ErrCorruptWAL) {
			t.Fatalf("venue %q: want ErrCorruptWAL, got %v", venue, err)
		}
	}
	if _, err := OpenVenueWAL(" ", "sim"); !errors.Is(err, ErrWALVenue) {
		t.Fatalf("a venue WAL without a file: want ErrWALVenue, got %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused open created the file: %v", err)
	}
}

func TestWALRejectsAMisplacedOrEmptyVenueRecord(t *testing.T) {
	for name, body := range map[string]string{
		"after another record": "{\"kind\":\"HALT\",\"ts_us\":1}\n{\"kind\":\"VENUE\",\"venue\":\"sim\"}\n",
		"no name":              "{\"kind\":\"VENUE\"}\n",
		"padded name":          "{\"kind\":\"VENUE\",\"venue\":\" sim\"}\n",
	} {
		if _, err := OpenWAL(venueWALPath(t, body)); !errors.Is(err, ErrCorruptWAL) {
			t.Fatalf("%s: want ErrCorruptWAL, got %v", name, err)
		}
	}
}
