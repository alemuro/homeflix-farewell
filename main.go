package main

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"
)

//go:embed all:web
var webFS embed.FS

// Config holds runtime configuration, all overridable via environment.
type Config struct {
	MaintainerrURL    string
	MaintainerrAPIKey string
	PlexBaseURL       string
	PlexMachineID     string // optional override; resolved from Plex API when empty
	Port              string
	CacheTTL          time.Duration
	HTTPTimeout       time.Duration
}

func loadConfig() Config {
	getenv := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}
	cfg := Config{
		MaintainerrURL:    getenv("MAINTAINTERR_URL", "https://maintainerr.immaleix.casa"),
		MaintainerrAPIKey: os.Getenv("MAINTAINTERR_API_KEY"),
		PlexBaseURL:       getenv("PLEX_BASE_URL", "https://plex.immaleix.casa"),
		PlexMachineID:     os.Getenv("PLEX_MACHINE_ID"),
		Port:              getenv("PORT", "3000"),
		CacheTTL:          60 * time.Second,
		HTTPTimeout:       15 * time.Second,
	}
	if v := os.Getenv("CACHE_TTL_SECONDS"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil {
			cfg.CacheTTL = d
		}
	}
	return cfg
}

func main() {
	cfg := loadConfig()
	client := newMaintainerrClient(cfg)
	app := &farewellApp{cfg: cfg, client: client}

	webSub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embed: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(webSub)))
	mux.HandleFunc("/api/farewell", app.handleFarewell)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	log.Printf("homeflix-farewell listening on :%s (maintainerr=%s, plex=%s)",
		cfg.Port, cfg.MaintainerrURL, cfg.PlexBaseURL)
	log.Fatal(http.ListenAndServe(":"+cfg.Port, mux))
}
