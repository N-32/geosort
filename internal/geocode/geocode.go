package geocode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// PlaceInfo stores a resolved human-readable place name including street address when available.
type PlaceInfo struct {
	StreetAddress string `json:"streetAddress"` // e.g. "1600 Amphitheatre Pkwy, Mountain View, California"
	ShortName     string `json:"shortName"`     // e.g. "Mountain View, California" or "Paris, France"
	DisplayName   string `json:"displayName"`   // Full Nominatim display_name
	HouseNumber   string `json:"houseNumber,omitempty"`
	Road          string `json:"road,omitempty"`
	Landmark      string `json:"landmark,omitempty"`
	City          string `json:"city,omitempty"`
	Region        string `json:"region,omitempty"`
	Country       string `json:"country,omitempty"`
}

// ReverseGeocoder resolves lat/lon coordinates via OpenStreetMap Nominatim with polite rate limiting & disk cache.
type ReverseGeocoder struct {
	cachePath string
	mu        sync.RWMutex
	cache     map[string]PlaceInfo

	reqMu       sync.Mutex
	lastRequest time.Time
	client      *http.Client
}

// New creates a ReverseGeocoder persisting resolved places to cachePath.
func New(cachePath string) *ReverseGeocoder {
	g := &ReverseGeocoder{
		cachePath: cachePath,
		cache:     make(map[string]PlaceInfo),
		client:    &http.Client{Timeout: 10 * time.Second},
	}
	g.loadCache()
	return g
}

// cacheKey rounds coordinates to ~11 m precision (0.0001 deg) so distinct street
// addresses are resolved accurately while photos at the same building share one lookup.
func cacheKey(lat, lon float64) string {
	return fmt.Sprintf("%.4f,%.4f", lat, lon)
}

// LookupCached checks the local cache without making any network requests.
func (g *ReverseGeocoder) LookupCached(lat, lon float64) (PlaceInfo, bool) {
	key := cacheKey(lat, lon)
	g.mu.RLock()
	info, ok := g.cache[key]
	g.mu.RUnlock()
	if ok && info.StreetAddress == "" {
		info.StreetAddress = info.ShortName
	}
	return info, ok
}

// LookupBestCached returns the street address (if available) or city name from cache.
func (g *ReverseGeocoder) LookupBestCached(lat, lon float64) (string, bool) {
	info, ok := g.LookupCached(lat, lon)
	if !ok {
		return "", false
	}
	if info.StreetAddress != "" {
		return info.StreetAddress, true
	}
	return info.ShortName, info.ShortName != ""
}

// LookupShortCached returns only the city/region short name if cached.
func (g *ReverseGeocoder) LookupShortCached(lat, lon float64) (string, bool) {
	info, ok := g.LookupCached(lat, lon)
	return info.ShortName, ok && info.ShortName != ""
}

// Reverse resolves coordinates using the cache first, then OpenStreetMap Nominatim
// at zoom=18 (building/street level) respecting the 1 req/sec policy.
func (g *ReverseGeocoder) Reverse(ctx context.Context, lat, lon float64) (PlaceInfo, error) {
	if info, ok := g.LookupCached(lat, lon); ok {
		return info, nil
	}

	// Respect Nominatim usage policy: max 1 request per second
	g.reqMu.Lock()
	defer g.reqMu.Unlock()

	// Re-check cache after acquiring lock
	if info, ok := g.LookupCached(lat, lon); ok {
		return info, nil
	}

	const minInterval = 1100 * time.Millisecond
	if wait := minInterval - time.Since(g.lastRequest); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return PlaceInfo{}, ctx.Err()
		}
	}
	g.lastRequest = time.Now()

	url := fmt.Sprintf("https://nominatim.openstreetmap.org/reverse?format=jsonv2&lat=%.6f&lon=%.6f&zoom=18&addressdetails=1&accept-language=en", lat, lon)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return PlaceInfo{}, err
	}
	req.Header.Set("User-Agent", "GeoSort-Desktop/0.3 (local personal photo organizer)")

	resp, err := g.client.Do(req)
	if err != nil {
		return PlaceInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return PlaceInfo{}, fmt.Errorf("nominatim status %d", resp.StatusCode)
	}

	var payload struct {
		DisplayName string            `json:"display_name"`
		Name        string            `json:"name"`
		Address     map[string]string `json:"address"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return PlaceInfo{}, err
	}

	info := buildPlaceInfo(payload.Name, payload.DisplayName, payload.Address)
	key := cacheKey(lat, lon)
	g.mu.Lock()
	g.cache[key] = info
	g.mu.Unlock()
	g.saveCache()
	return info, nil
}

func buildPlaceInfo(name, displayName string, addr map[string]string) PlaceInfo {
	houseNum := strings.TrimSpace(addr["house_number"])
	road := firstNonEmpty(
		addr["road"],
		addr["pedestrian"],
		addr["footway"],
		addr["path"],
		addr["residential"],
		addr["street"],
	)
	landmark := firstNonEmpty(
		addr["tourism"],
		addr["historic"],
		addr["leisure"],
		addr["amenity"],
		addr["building"],
		addr["natural"],
		addr["attraction"],
		name,
	)
	neighbourhood := firstNonEmpty(
		addr["neighbourhood"],
		addr["suburb"],
		addr["quarter"],
		addr["hamlet"],
	)
	city := firstNonEmpty(
		addr["city"],
		addr["town"],
		addr["village"],
		addr["municipality"],
		addr["suburb"],
		addr["county"],
		neighbourhood,
		landmark,
	)
	region := firstNonEmpty(addr["state"], addr["region"], addr["province"])
	country := strings.TrimSpace(addr["country"])
	countryCode := strings.ToUpper(strings.TrimSpace(addr["country_code"]))

	// Build city-level ShortName (e.g. "San Francisco, California" or "Paris, France")
	var shortParts []string
	if city != "" {
		shortParts = append(shortParts, city)
	}
	if countryCode == "US" || countryCode == "CA" || countryCode == "AU" {
		if region != "" && !strings.EqualFold(region, city) {
			shortParts = append(shortParts, region)
		} else if country != "" {
			shortParts = append(shortParts, country)
		}
	} else {
		if country != "" && !strings.EqualFold(country, city) {
			shortParts = append(shortParts, country)
		} else if region != "" && !strings.EqualFold(region, city) {
			shortParts = append(shortParts, region)
		}
	}
	shortName := strings.Join(shortParts, ", ")
	if shortName == "" {
		shortName = displayName
	}

	// Build detailed StreetAddress (e.g. "1600 Amphitheatre Pkwy, Mountain View, California")
	var streetLine string
	if houseNum != "" && road != "" {
		streetLine = houseNum + " " + road
	} else if road != "" {
		streetLine = road
	} else if landmark != "" && !strings.EqualFold(landmark, city) {
		streetLine = landmark
	} else if neighbourhood != "" && !strings.EqualFold(neighbourhood, city) {
		streetLine = neighbourhood
	}

	var addrParts []string
	if streetLine != "" {
		addrParts = append(addrParts, streetLine)
	}
	if city != "" && !strings.EqualFold(city, streetLine) {
		addrParts = append(addrParts, city)
	}
	if countryCode == "US" || countryCode == "CA" || countryCode == "AU" {
		if region != "" && !strings.EqualFold(region, city) {
			addrParts = append(addrParts, region)
		}
	} else {
		if country != "" && !strings.EqualFold(country, city) {
			addrParts = append(addrParts, country)
		}
	}

	streetAddress := strings.Join(addrParts, ", ")
	if streetAddress == "" {
		streetAddress = shortName
	}
	if len(shortName) > 64 {
		shortName = shortName[:64]
	}
	if len(streetAddress) > 96 {
		streetAddress = streetAddress[:96]
	}

	return PlaceInfo{
		StreetAddress: streetAddress,
		ShortName:     shortName,
		DisplayName:   displayName,
		HouseNumber:   houseNum,
		Road:          road,
		Landmark:      landmark,
		City:          city,
		Region:        region,
		Country:       country,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v != "" {
			return v
		}
	}
	return ""
}

func (g *ReverseGeocoder) loadCache() {
	if g.cachePath == "" {
		return
	}
	data, err := os.ReadFile(g.cachePath)
	if err != nil {
		return
	}
	var m map[string]PlaceInfo
	if err := json.Unmarshal(data, &m); err == nil && m != nil {
		g.cache = m
	}
}

func (g *ReverseGeocoder) saveCache() {
	if g.cachePath == "" {
		return
	}
	g.mu.RLock()
	data, err := json.MarshalIndent(g.cache, "", "  ")
	g.mu.RUnlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(g.cachePath), 0o755)
	_ = os.WriteFile(g.cachePath, data, 0o644)
}
