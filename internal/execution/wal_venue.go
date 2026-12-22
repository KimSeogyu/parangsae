package execution

import (
	"fmt"
	"strings"
)

const walVenueKind = "VENUE"

func validateVenueWALRecord(rec WALRecord) error {
	if rec.Venue == "" || rec.Venue != strings.TrimSpace(rec.Venue) {
		return fmt.Errorf("%w: invalid VENUE record %q", ErrCorruptWAL, rec.Venue)
	}
	return nil
}

func (w *WAL) venue() (string, bool) {
	recs := w.Records()
	if len(recs) > 0 && recs[0].Kind == walVenueKind {
		return recs[0].Venue, true
	}
	return "", len(recs) > 0
}

func (w *WAL) BindVenue(venue string) error {
	bound, used := w.venue()
	if bound == venue {
		return nil
	}
	if used || venue == "" {
		return fmt.Errorf("%w: it belongs to venue %q, not %q", ErrWALVenue, bound, venue)
	}
	return w.Append(WALRecord{Kind: walVenueKind, Venue: venue})
}
