package main

import (
	"log/slog"
	"os"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func FormatMarket(m instrument.Market) (string, error) {
	return instrument.FormatMarket(m)
}

func ParseMarket(raw string) (instrument.Market, error) {
	return instrument.ParseMarket(raw)
}

func WriteStreamJSONL(path string, records []streamjsonl.Record) error {
	raw, err := streamjsonl.EncodeRecords(records)
	if err != nil {
		return err
	}
	return forward.WriteFileAtomic(path, raw, 0o600)
}

func LoadStreamJSONL(path string) (*timeline.Stream, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	return streamjsonl.Decode(f)
}

func loadReportedStream(path string, logger *slog.Logger) (*timeline.Stream, string, error) {
	stream, sha, err := LoadStreamJSONL(path)
	if err != nil {
		return nil, "", err
	}
	if quarantined := event.QuarantinedIn(stream); len(quarantined) > 0 {
		logger.Warn("stream disclosures quarantined with unread core fields", "path", path, "count", len(quarantined), "disclosures", quarantined)
	}
	return stream, sha, nil
}
