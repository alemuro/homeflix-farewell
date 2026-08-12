package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
)

// ServarrAction values (Maintainerr contracts): 0=DELETE, 1=UNMONITOR_DELETE_ALL,
// 2=UNMONITOR_DELETE_EXISTING, 3=UNMONITOR, 4=DO_NOTHING, 5=DELETE_SHOW_IF_EMPTY,
// 6=UNMONITOR_SHOW_IF_EMPTY, 7=CHANGE_QUALITY_PROFILE.
//
// A collection only removes media from Plex when its action deletes files.
var deleteActions = map[int]bool{0: true, 1: true, 2: true, 5: true}

// --- API response models (subset of Maintainerr's surface) ---

type collection struct {
	ID              int    `json:"id"`
	Title           string `json:"title"`
	IsActive        bool   `json:"isActive"`
	ArrAction       int    `json:"arrAction"`
	DeleteAfterDays int    `json:"deleteAfterDays"`
}

type mediaPage struct {
	TotalSize int         `json:"totalSize"`
	Items     []mediaItem `json:"items"`
}

type mediaItem struct {
	MediaServerID string     `json:"mediaServerId"`
	AddDate       string     `json:"addDate"`
	ImagePath     string     `json:"image_path"`
	MediaData     *mediaData `json:"mediaData"`
}

type mediaData struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ParentTitle string `json:"parentTitle"`
	Type        string `json:"type"` // movie | show | season | episode
	Index       int    `json:"index"`
}

type plexServer struct {
	ClientIdentifier string   `json:"clientIdentifier"`
	Provides         []string `json:"provides"`
	Owned            bool     `json:"owned"`
}

// --- Client ---

type maintainerrClient struct {
	cfg  Config
	http *http.Client

	machineMu sync.Mutex
	machineID string
}

func newMaintainerrClient(cfg Config) *maintainerrClient {
	return &maintainerrClient{
		cfg:  cfg,
		http: &http.Client{Timeout: cfg.HTTPTimeout},
	}
}

func (c *maintainerrClient) get(ctx context.Context, path string, out any) error {
	url := strings.TrimRight(c.cfg.MaintainerrURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "homeflix-farewell/1.0")
	if c.cfg.MaintainerrAPIKey != "" {
		req.Header.Set("x-api-key", c.cfg.MaintainerrAPIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("maintainerr %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("maintainerr %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// collections returns all collections configured to take a deletion action.
func (c *maintainerrClient) collections(ctx context.Context) ([]collection, error) {
	var all []collection
	if err := c.get(ctx, "/api/collections", &all); err != nil {
		return nil, err
	}
	kept := all[:0]
	for _, col := range all {
		if col.IsActive && col.DeleteAfterDays > 0 && deleteActions[col.ArrAction] {
			kept = append(kept, col)
		}
	}
	return kept, nil
}

// collectionMedia fetches every member of a collection (paginated defensively).
func (c *maintainerrClient) collectionMedia(ctx context.Context, collectionID int) ([]mediaItem, error) {
	var items []mediaItem
	for page := 1; page <= 20; page++ {
		var p mediaPage
		if err := c.get(ctx, fmt.Sprintf("/api/collections/media/%d/content/%d", collectionID, page), &p); err != nil {
			return nil, err
		}
		items = append(items, p.Items...)
		if len(items) >= p.TotalSize || len(p.Items) == 0 {
			break
		}
	}
	return items, nil
}

// plexMachineID resolves the Plex server identifier used for deep links,
// cached after the first successful lookup.
func (c *maintainerrClient) plexMachineID(ctx context.Context) (string, error) {
	if c.cfg.PlexMachineID != "" {
		return c.cfg.PlexMachineID, nil
	}
	c.machineMu.Lock()
	defer c.machineMu.Unlock()
	if c.machineID != "" {
		return c.machineID, nil
	}
	var servers []plexServer
	if err := c.get(ctx, "/api/settings/plex/devices/servers", &servers); err != nil {
		return "", err
	}
	for _, s := range servers {
		if !s.Owned {
			continue
		}
		for _, p := range s.Provides {
			if p == "server" {
				c.machineID = s.ClientIdentifier
				log.Printf("plex machine id resolved: %s", s.ClientIdentifier)
				return c.machineID, nil
			}
		}
	}
	return "", fmt.Errorf("no owned Plex server found in Maintainerr settings")
}
