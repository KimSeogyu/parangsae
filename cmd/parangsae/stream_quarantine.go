package main

import (
	"log/slog"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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
