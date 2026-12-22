package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const walVenueKind = "VENUE"

func validateVenueWALRecord(rec WALRecord) error {
	if rec.Venue == "" || rec.Venue != strings.TrimSpace(rec.Venue) {
		return fmt.Errorf("%w: invalid VENUE record %q", ErrCorruptWAL, rec.Venue)
	}
	return nil
}

func OpenVenueWAL(path, venue string) (*WAL, error) {
	rec := WALRecord{Kind: walVenueKind, Venue: venue}
	if err := validateVenueWALRecord(rec); err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: the WAL of venue %q needs a file path", ErrWALVenue, venue)
	}
	if err := createVenueWAL(path, rec); err != nil {
		return nil, fmt.Errorf("wal create for venue %q: %w", venue, err)
	}
	return openOwnedWAL(path, venue)
}

func (w *WAL) requireVenue(venue string) error {
	owner := ""
	if len(w.records) > 0 && w.records[0].Kind == walVenueKind {
		owner = w.records[0].Venue
	}
	if owner == venue {
		return nil
	}
	if owner == "" {
		return fmt.Errorf("%w: %s existed without a VENUE record, so venue %q cannot use it; name a new file", ErrWALVenue, w.path, venue)
	}
	return fmt.Errorf("%w: %s belongs to venue %q, not %q", ErrWALVenue, w.path, owner, venue)
}

func createVenueWAL(path string, rec WALRecord) error {
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, writeErr := tmp.Write(append(line, '\n'))
	if err := errors.Join(writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDir(dir)
}
