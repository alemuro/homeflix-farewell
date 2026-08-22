package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMakeItem(t *testing.T) {
	app := &farewellApp{}
	now := time.Now()
	plexBase := "https://plex.example.com/details?key="

	// Movie test
	movieItem := mediaItem{
		MediaServerID: "1001",
		AddDate:       "2026-08-15T12:00:00Z",
		ImagePath:     "https://image.example.com/movie.jpg",
		SizeBytes:     5368709120, // ~5.37 GB
		MediaData: &mediaData{
			ID:    "1001",
			Title: "Inception",
			Type:  "movie",
		},
	}

	it := app.makeItem(movieItem, now, plexBase)
	if it.Key != "1001" || it.Title != "Inception" || it.Type != "movie" {
		t.Fatalf("unexpected movie item: %+v", it)
	}
	if it.Size != 5368709120 {
		t.Fatalf("expected size 5368709120, got %d", it.Size)
	}
	if it.Subtitle != "" {
		t.Fatalf("expected empty subtitle for movie, got %q", it.Subtitle)
	}

	// Season test
	seasonItem := mediaItem{
		MediaServerID: "2001",
		AddDate:       "2026-08-15T12:00:00Z",
		ImagePath:     "https://image.example.com/season.jpg",
		SizeBytes:     25099823677, // ~25.1 GB
		MediaData: &mediaData{
			ID:          "2001",
			Title:       "Season 3",
			ParentTitle: "Succession",
			Type:        "season",
			Index:       3,
		},
	}

	seasonIt := app.makeItem(seasonItem, now, plexBase)
	if seasonIt.Key != "2001" || seasonIt.Title != "Succession" || seasonIt.Type != "season" {
		t.Fatalf("unexpected season item: %+v", seasonIt)
	}
	if seasonIt.Subtitle != "Temporada 3" {
		t.Fatalf("expected subtitle 'Temporada 3', got %q", seasonIt.Subtitle)
	}
	if seasonIt.Size != 25099823677 {
		t.Fatalf("expected size 25099823677, got %d", seasonIt.Size)
	}

	// JSON serialization test
	data, err := json.Marshal(seasonIt)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	var unmarshaled map[string]any
	if err := json.Unmarshal(data, &unmarshaled); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}
	if sizeVal, ok := unmarshaled["size"].(float64); !ok || int64(sizeVal) != 25099823677 {
		t.Fatalf("expected size in JSON to be 25099823677, got %v", unmarshaled["size"])
	}
}
