package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	// Embeds the IANA timezone database in the binary so Europe/Madrid
	// resolves even on scratch images without /usr/share/zoneinfo.
	_ "time/tzdata"
)

var madrid *time.Location

func init() {
	var err error
	madrid, err = time.LoadLocation("Europe/Madrid")
	if err != nil {
		panic("load Europe/Madrid tz: " + err.Error())
	}
}

// --- API response ---

type FarewellResponse struct {
	GeneratedAt string      `json:"generatedAt"`
	Total       int         `json:"total"`
	PlexBase    string      `json:"plexBase"`
	Groups      []*DayGroup `json:"groups"`
}

type DayGroup struct {
	Date      string          `json:"date"`      // YYYY-MM-DD (Europe/Madrid)
	Label     string          `json:"label"`     // "D'aqui 3 dies"
	DateLabel string          `json:"dateLabel"` // "18 d'agost"
	Items     []*FarewellItem `json:"items"`
}

type FarewellItem struct {
	Key      string `json:"key"`      // Plex rating key (mediaServerId)
	Title    string `json:"title"`    // show/movie title
	Subtitle string `json:"subtitle"` // "Temporada 3", empty otherwise
	Size     int64  `json:"size"`     // deletion size in bytes
	Type     string `json:"type"`     // movie | show | season
	Poster   string `json:"poster"`
	PlexURL  string `json:"plexUrl"`
}

// --- App ---

type farewellApp struct {
	cfg    Config
	client *maintainerrClient

	mu       sync.Mutex
	cached   []byte
	cachedAt time.Time
}

func (a *farewellApp) handleFarewell(w http.ResponseWriter, r *http.Request) {
	body, err := a.farewellJSON(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "max-age=30")
	_, _ = w.Write(body)
}

func (a *farewellApp) farewellJSON(ctx context.Context) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cached != nil && time.Since(a.cachedAt) < a.cfg.CacheTTL {
		return a.cached, nil
	}
	resp, err := a.buildFarewell(ctx)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	a.cached = body
	a.cachedAt = time.Now()
	return body, nil
}

// buildFarewell fetches every deleting collection, computes each item's
// deletion date, deduplicates and groups by day.
func (a *farewellApp) buildFarewell(ctx context.Context) (*FarewellResponse, error) {
	cols, err := a.client.collections(ctx)
	if err != nil {
		return nil, err
	}

	machineID, err := a.client.plexMachineID(ctx)
	if err != nil {
		// Deep links are degraded but the list is still useful.
		machineID = ""
	}
	plexBase := a.cfg.PlexBaseURL
	if machineID != "" {
		plexBase = fmt.Sprintf("%s/web/index.html#!/server/%s/details?key=", plexBase, machineID)
	}

	type entry struct {
		item         *FarewellItem
		deletionDate time.Time
	}
	byKey := map[string]*entry{}

	// Fetch each collection's media in parallel: the maintainerr
	// content endpoints can take ~30s each (they resolve full mediaData
	// per item), so fetching them sequentially would be twice as slow.
	type colResult struct {
		col   collection
		items []mediaItem
		err   error
	}
	results := make(chan colResult, len(cols))
	var wg sync.WaitGroup
	for _, col := range cols {
		wg.Add(1)
		go func(c collection) {
			defer wg.Done()
			items, err := a.client.collectionMedia(ctx, c.ID)
			results <- colResult{col: c, items: items, err: err}
		}(col)
	}
	wg.Wait()
	close(results)

	for res := range results {
		if res.err != nil {
			return nil, fmt.Errorf("collection %d (%s): %w", res.col.ID, res.col.Title, res.err)
		}
		for _, m := range res.items {
			if m.MediaData == nil {
				continue
			}
			added, ok := parseAddDate(m.AddDate)
			if !ok {
				continue
			}
			deletion := added.In(madrid).AddDate(0, 0, res.col.DeleteAfterDays)
			it := a.makeItem(m, deletion, plexBase)
			if prev, seen := byKey[m.MediaServerID]; seen {
				if deletion.Before(prev.deletionDate) {
					prev.item = it
					prev.deletionDate = deletion
				}
				continue
			}
			byKey[m.MediaServerID] = &entry{item: it, deletionDate: deletion}
		}
	}

	groups := make(map[string]*DayGroup)
	for _, e := range byKey {
		day := e.deletionDate.Format("2006-01-02")
		g, ok := groups[day]
		if !ok {
			g = &DayGroup{
				Date:      day,
				DateLabel: dateLabel(e.deletionDate),
				Items:     []*FarewellItem{},
			}
			groups[day] = g
		}
		g.Items = append(g.Items, e.item)
	}

	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	now := time.Now().In(madrid)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, madrid)
	resp := &FarewellResponse{
		GeneratedAt: now.Format(time.RFC3339),
		PlexBase:    plexBase,
		Groups:      make([]*DayGroup, 0, len(keys)),
	}
	for _, k := range keys {
		g := groups[k]
		d, _ := time.ParseInLocation("2006-01-02", g.Date, madrid)
		g.Label = dayLabel(int(d.Sub(today).Hours() / 24))
		sort.Slice(g.Items, func(i, j int) bool {
			return strings.ToLower(g.Items[i].Title) < strings.ToLower(g.Items[j].Title)
		})
		resp.Groups = append(resp.Groups, g)
		resp.Total += len(g.Items)
	}
	return resp, nil
}

func (a *farewellApp) makeItem(m mediaItem, deletion time.Time, plexBase string) *FarewellItem {
	md := m.MediaData
	it := &FarewellItem{
		Key:     md.ID,
		Title:   md.Title,
		Size:    m.SizeBytes,
		Type:    md.Type,
		Poster:  m.ImagePath,
		PlexURL: plexBase + md.ID,
	}
	switch md.Type {
	case "season":
		if md.ParentTitle != "" {
			it.Title = md.ParentTitle
		}
		it.Subtitle = fmt.Sprintf("Temporada %d", md.Index)
	}
	return it
}

// --- Parsing & labels ---

var addDateLayouts = []string{
	time.RFC3339, "2006-01-02 15:04:05.000", "2006-01-02 15:04:05",
}

func parseAddDate(s string) (time.Time, bool) {
	for _, layout := range addDateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var caMonths = [12]string{
	"gener", "febrer", "març", "abril", "maig", "juny",
	"juliol", "agost", "setembre", "octubre", "novembre", "desembre",
}

func dateLabel(t time.Time) string {
	day := t.Day()
	month := caMonths[t.Month()-1]
	switch month[0] {
	case 'a', 'e', 'i', 'o', 'u':
		return fmt.Sprintf("%d d'%s", day, month)
	default:
		return fmt.Sprintf("%d de %s", day, month)
	}
}

func dayLabel(days int) string {
	switch {
	case days <= 0:
		return "Avui"
	case days == 1:
		return "Demà"
	case days <= 6:
		return fmt.Sprintf("D'aqui %d dies", days)
	case days == 7:
		return "D'aqui una setmana"
	case days <= 13:
		return fmt.Sprintf("D'aqui %d dies", days)
	case days <= 20:
		return "D'aqui 2 setmanes"
	case days <= 27:
		return "D'aqui 3 setmanes"
	case days <= 34:
		return "D'aqui un mes"
	default:
		months := days / 30
		if months == 1 {
			return "D'aqui un mes"
		}
		return fmt.Sprintf("D'aqui %d mesos", months)
	}
}
