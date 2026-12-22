package main

import (
	"log/slog"

	"parangsae/internal/event"
	"parangsae/internal/timeline"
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
