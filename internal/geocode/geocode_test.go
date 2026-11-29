package geocode

import (
	"path/filepath"
	"testing"
)

func TestBuildPlaceInfoAndCache(t *testing.T) {
	// US address includes house_number + road + city + state
	us := buildPlaceInfo("", "1600 Amphitheatre Parkway, Mountain View, California, United States", map[string]string{
		"house_number": "1600",
		"road":         "Amphitheatre Parkway",
		"city":         "Mountain View",
		"state":        "California",
		"country":      "United States",
		"country_code": "us",
	})
	if us.ShortName != "Mountain View, California" {
		t.Fatalf("unexpected US short name: %q", us.ShortName)
	}
	if us.StreetAddress != "1600 Amphitheatre Parkway, Mountain View, California" {
		t.Fatalf("unexpected US street address: %q", us.StreetAddress)
	}

	// International address with road (no house number)
	fr := buildPlaceInfo("", "Rue de Rivoli, Paris, Île-de-France, France", map[string]string{
		"road":         "Rue de Rivoli",
		"city":         "Paris",
		"state":        "Île-de-France",
		"country":      "France",
		"country_code": "fr",
	})
	if fr.ShortName != "Paris, France" {
		t.Fatalf("unexpected FR short name: %q", fr.ShortName)
	}
	if fr.StreetAddress != "Rue de Rivoli, Paris, France" {
		t.Fatalf("unexpected FR street address: %q", fr.StreetAddress)
	}

	// Persistent cache round-trip at ~11m precision (0.0001 deg)
	cacheFile := filepath.Join(t.TempDir(), "geo.json")
	g1 := New(cacheFile)
	g1.mu.Lock()
	g1.cache[cacheKey(48.85662, 2.35221)] = fr
	g1.mu.Unlock()
	g1.saveCache()

	g2 := New(cacheFile)
	gotBest, ok := g2.LookupBestCached(48.85664, 2.35223)
	if !ok || gotBest != "Rue de Rivoli, Paris, France" {
		t.Fatalf("expected cached street address; got ok=%v val=%q", ok, gotBest)
	}
	// A different street ~200m away must NOT collide with the cached address
	if _, ok := g2.LookupBestCached(48.8586, 2.3522); ok {
		t.Fatalf("expected distinct street 200m away not to collide in cache")
	}
}
