package tiles

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Provider describes a map tile provider surfaced in Map Info and served via the local proxy.
type Provider struct {
	ID          string `json:"id"`
	ShortLabel  string `json:"shortLabel"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Attribution string `json:"attribution"`
	SourceURL   string `json:"sourceUrl"`
	APIKeyInfo  string `json:"apiKeyInfo"`
	MaxZoom     int    `json:"maxZoom"`
	ContentType string `json:"-"`
	urlTemplate string
}

// BuiltinProviders lists free, zero-API-key map providers verified to work reliably.
var BuiltinProviders = []Provider{
	{
		ID:          "osm",
		ShortLabel:  "OSM",
		Name:        "OpenStreetMap Standard",
		Description: "Detailed community-maintained street & landmark map worldwide.",
		Attribution: "&copy; <a href=\"https://www.openstreetmap.org/copyright\" target=\"_blank\" rel=\"noreferrer\">OpenStreetMap</a> contributors (ODbL)",
		SourceURL:   "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		APIKeyInfo:  "None required (free)",
		MaxZoom:     19,
		ContentType: "image/png",
		urlTemplate: "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
	},
	{
		ID:          "esri-street",
		ShortLabel:  "Street",
		Name:        "Esri World Street Map",
		Description: "Clean highway and city street cartography from ArcGIS Online.",
		Attribution: "Tiles &copy; Esri &mdash; Esri, TomTom, Garmin, FAO, NOAA, USGS",
		SourceURL:   "https://server.arcgisonline.com/ArcGIS/rest/services/World_Street_Map/MapServer/tile/{z}/{y}/{x}",
		APIKeyInfo:  "None required (free)",
		MaxZoom:     19,
		ContentType: "image/jpeg",
		urlTemplate: "https://server.arcgisonline.com/ArcGIS/rest/services/World_Street_Map/MapServer/tile/{z}/{y}/{x}",
	},
	{
		ID:          "esri-topo",
		ShortLabel:  "Topo",
		Name:        "Esri World Topographic",
		Description: "Soft neutral terrain, parks, and landmarks — great for trip photos.",
		Attribution: "Tiles &copy; Esri &mdash; Esri, DeLorme, NAVTEQ, USGS, Intermap, IPC, NRCAN, METI",
		SourceURL:   "https://server.arcgisonline.com/ArcGIS/rest/services/World_Topo_Map/MapServer/tile/{z}/{y}/{x}",
		APIKeyInfo:  "None required (free)",
		MaxZoom:     19,
		ContentType: "image/jpeg",
		urlTemplate: "https://server.arcgisonline.com/ArcGIS/rest/services/World_Topo_Map/MapServer/tile/{z}/{y}/{x}",
	},
	{
		ID:          "esri-satellite",
		ShortLabel:  "Satellite",
		Name:        "Esri World Imagery",
		Description: "High-resolution aerial and satellite photography.",
		Attribution: "Tiles &copy; Esri &mdash; Source: Esri, Maxar, Earthstar Geographics, GIS User Community",
		SourceURL:   "https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}",
		APIKeyInfo:  "None required (free)",
		MaxZoom:     19,
		ContentType: "image/jpeg",
		urlTemplate: "https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}",
	},
	{
		ID:          "opentopo",
		ShortLabel:  "Terrain",
		Name:        "OpenTopoMap",
		Description: "Topographic map with elevation contours and hiking trails.",
		Attribution: "Map data: &copy; OpenStreetMap contributors, SRTM | Style: &copy; OpenTopoMap (CC-BY-SA)",
		SourceURL:   "https://tile.opentopomap.org/{z}/{x}/{y}.png",
		APIKeyInfo:  "None required (free)",
		MaxZoom:     17,
		ContentType: "image/png",
		urlTemplate: "https://tile.opentopomap.org/{z}/{x}/{y}.png",
	},
}

// CacheStats reports local cached tile usage.
type CacheStats struct {
	CacheDir  string `json:"cacheDir"`
	TileCount int    `json:"tileCount"`
	TotalSize int64  `json:"totalBytes"`
}

// Proxy fetches and caches map tiles on disk with proper User-Agent headers.
type Proxy struct {
	cacheDir      string
	providersByID map[string]Provider
	client        *http.Client
	mu            sync.RWMutex
	customURL     string
	ttl           time.Duration
}

// NewProxy constructs a disk-backed map tile proxy.
func NewProxy(cacheDir, customURL string) *Proxy {
	_ = os.MkdirAll(cacheDir, 0o755)
	byID := make(map[string]Provider, len(BuiltinProviders))
	for _, p := range BuiltinProviders {
		byID[p.ID] = p
	}
	return &Proxy{
		cacheDir:      cacheDir,
		providersByID: byID,
		client: &http.Client{
			Timeout: 12 * time.Second,
		},
		customURL: strings.TrimSpace(customURL),
		ttl:       14 * 24 * time.Hour,
	}
}

// SetCustomURL updates the optional custom tile template URL.
func (p *Proxy) SetCustomURL(url string) {
	p.mu.Lock()
	p.customURL = strings.TrimSpace(url)
	p.mu.Unlock()
}

// CustomURL returns the configured custom tile template URL.
func (p *Proxy) CustomURL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.customURL
}

// Providers returns all built-in providers (plus "custom" if configured).
func (p *Proxy) Providers() []Provider {
	out := make([]Provider, len(BuiltinProviders))
	copy(out, BuiltinProviders)
	if custom := p.CustomURL(); custom != "" {
		out = append(out, Provider{
			ID:          "custom",
			ShortLabel:  "Custom",
			Name:        "Custom Tile Server",
			Description: "User-configured map tile URL template.",
			Attribution: "Custom map tiles",
			SourceURL:   custom,
			APIKeyInfo:  "User-supplied URL",
			MaxZoom:     19,
			ContentType: "image/png",
			urlTemplate: custom,
		})
	}
	return out
}

// Stats returns disk usage statistics for cached map tiles.
func (p *Proxy) Stats() CacheStats {
	st := CacheStats{CacheDir: p.cacheDir}
	_ = filepath.WalkDir(p.cacheDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			st.TileCount++
			st.TotalSize += info.Size()
		}
		return nil
	})
	return st
}

// ClearCache removes all locally cached map tiles.
func (p *Proxy) ClearCache() error {
	entries, err := os.ReadDir(p.cacheDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(p.cacheDir, e.Name()))
	}
	return nil
}

// ServeTile handles GET /api/tiles/{layer}/{z}/{x}/{y}
func (p *Proxy) ServeTile(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/tiles/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 4 {
		http.NotFound(w, r)
		return
	}
	layerID := parts[0]
	z, err1 := strconv.Atoi(parts[1])
	x, err2 := strconv.Atoi(parts[2])
	yStr := strings.TrimSuffix(strings.TrimSuffix(parts[3], ".png"), ".jpg")
	y, err3 := strconv.Atoi(yStr)
	if err1 != nil || err2 != nil || err3 != nil || z < 0 || z > 20 || x < 0 || y < 0 {
		http.Error(w, "invalid tile coordinates", http.StatusBadRequest)
		return
	}
	maxCoord := 1 << z
	if x >= maxCoord || y >= maxCoord {
		http.Error(w, "tile out of bounds", http.StatusBadRequest)
		return
	}

	var tmpl, defaultCT string
	if layerID == "custom" {
		tmpl = p.CustomURL()
		defaultCT = "image/png"
		if tmpl == "" {
			http.Error(w, "custom tile URL not configured", http.StatusNotFound)
			return
		}
	} else {
		prov, ok := p.providersByID[layerID]
		if !ok {
			http.Error(w, "unknown map layer", http.StatusNotFound)
			return
		}
		tmpl = prov.urlTemplate
		defaultCT = prov.ContentType
	}

	cachePath := filepath.Join(p.cacheDir, layerID, strconv.Itoa(z), fmt.Sprintf("%d_%d.tile", x, y))
	if layerID != "custom" {
		if info, err := os.Stat(cachePath); err == nil && time.Since(info.ModTime()) < p.ttl {
			if data, err := os.ReadFile(cachePath); err == nil && len(data) > 0 {
				w.Header().Set("Content-Type", detectImageContentType(data, defaultCT))
				w.Header().Set("Cache-Control", "public, max-age=604800")
				w.Header().Set("X-Tile-Cache", "HIT")
				_, _ = w.Write(data)
				return
			}
		}
	}

	upstreamURL := strings.NewReplacer(
		"{z}", strconv.Itoa(z),
		"{x}", strconv.Itoa(x),
		"{y}", strconv.Itoa(y),
		"{s}", "a",
	).Replace(tmpl)

	data, ct, err := p.fetchUpstream(r.Context(), upstreamURL, defaultCT)
	if err != nil {
		// Serve stale cached tile if offline!
		if stale, rerr := os.ReadFile(cachePath); rerr == nil && len(stale) > 0 {
			w.Header().Set("Content-Type", detectImageContentType(stale, defaultCT))
			w.Header().Set("X-Tile-Cache", "STALE")
			_, _ = w.Write(stale)
			return
		}
		http.Error(w, fmt.Sprintf("tile fetch failed: %v", err), http.StatusBadGateway)
		return
	}

	if layerID != "custom" {
		_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
		_ = os.WriteFile(cachePath, data, 0o644)
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	w.Header().Set("X-Tile-Cache", "MISS")
	_, _ = w.Write(data)
}

func (p *Proxy) fetchUpstream(ctx context.Context, rawURL, defaultCT string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	// Polite, identifying User-Agent per OpenStreetMap Tile Usage Policy
	req.Header.Set("User-Agent", "GeoSort-Desktop/1.1 (local personal photo map organizer)")
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,*/*")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, "", err
	}
	if len(body) < 64 {
		return nil, "", fmt.Errorf("empty tile response")
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		ct = detectImageContentType(body, defaultCT)
	}
	return body, ct, nil
}

func detectImageContentType(b []byte, fallback string) string {
	if len(b) >= 4 && b[0] == 0x89 && b[1] == 'P' && b[2] == 'N' && b[3] == 'G' {
		return "image/png"
	}
	if len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return "image/jpeg"
	}
	if len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		return "image/webp"
	}
	return fallback
}
