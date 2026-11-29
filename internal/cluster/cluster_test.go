package cluster

import (
	"testing"
	"time"

	"geosort/internal/media"
)

func TestBuildGroupsSpatialTemporalAndNoGPS(t *testing.T) {
	t0 := time.Date(2025, 7, 10, 10, 0, 0, 0, time.UTC)

	items := []media.MediaItem{
		// Paris trip (2 photos, 1 hour apart, 2 km apart)
		{ID: "p1", Kind: "photo", HasGPS: true, Lat: 48.8566, Lon: 2.3522, TakenAt: t0},
		{ID: "p2", Kind: "photo", HasGPS: true, Lat: 48.8606, Lon: 2.3376, TakenAt: t0.Add(2 * time.Hour)},
		// No-GPS photo taken 1 hour after Paris trip -> should match Paris!
		{ID: "ng1", Kind: "photo", HasGPS: false, TakenAt: t0.Add(3 * time.Hour)},
		// Rome trip next day (~1100 km away) -> must be separate cluster!
		{ID: "r1", Kind: "photo", HasGPS: true, Lat: 41.9028, Lon: 12.4964, TakenAt: t0.Add(24 * time.Hour)},
		{ID: "r2", Kind: "video", HasGPS: true, Lat: 41.8902, Lon: 12.4922, TakenAt: t0.Add(26 * time.Hour)},
		// Back in Paris 6 months later -> must be separate cluster!
		{ID: "p3", Kind: "photo", HasGPS: true, Lat: 48.8566, Lon: 2.3522, TakenAt: t0.AddDate(0, 6, 0)},
		// Unmatched No-GPS photo from another month
		{ID: "ng2", Kind: "photo", HasGPS: false, TakenAt: t0.AddDate(0, 3, 0)},
	}

	lookup := func(lat, lon float64) (string, bool) {
		if lat > 45 {
			return "Paris, France", true
		}
		return "Rome, Italy", true
	}

	groups := BuildGroups(items, Options{
		MaxDistanceKm:  25,
		MaxTimeGapHrs:  72,
		Template:       "{Date}_{Place}",
		NoGPSMode:      "match_time",
		NoGPSWindowHrs: 6,
	}, lookup)

	// Expect 4 groups: Paris Jul (3 items incl ng1), Rome Jul (2 items), Paris Jan (1 item), NoGPS Oct (1 item)
	if len(groups) != 4 {
		t.Fatalf("expected 4 groups, got %d: %+v", len(groups), groups)
	}
	if len(groups[0].ItemIDs) != 3 || groups[0].NoGPSMatched != 1 {
		t.Fatalf("expected first group (Paris Jul) to include 1 matched No-GPS item, got %+v", groups[0])
	}
	if groups[0].FolderName != "2025-07-10_Paris_France" {
		t.Fatalf("unexpected folder name: %q", groups[0].FolderName)
	}
	if groups[1].VideoCount != 1 || groups[1].PhotoCount != 1 {
		t.Fatalf("expected Rome group to have 1 photo + 1 video, got %+v", groups[1])
	}
	if groups[3].HasGPS {
		t.Fatalf("expected last group to be unmatched No-GPS")
	}
}

func TestSanitizeSegment(t *testing.T) {
	got := SanitizeSegment(`Paris: "City / Light"? *2025*`)
	if got != "Paris-_City-Light_2025" {
		t.Fatalf("unexpected sanitized segment: %q", got)
	}
}

func TestBuildGroupsAllTimeAndUltraSmallDistance(t *testing.T) {
	t2021 := time.Date(2021, 5, 1, 10, 0, 0, 0, time.UTC)
	t2025 := time.Date(2025, 11, 20, 15, 0, 0, 0, time.UTC)

	// Two photos at the exact same building (5m apart) taken 4.5 years apart,
	// plus a third photo at a neighboring building 40m away.
	items := []media.MediaItem{
		{ID: "b1_2021", Kind: "photo", HasGPS: true, Lat: 37.42200, Lon: -122.08400, TakenAt: t2021},
		{ID: "b1_2025", Kind: "photo", HasGPS: true, Lat: 37.42204, Lon: -122.08400, TakenAt: t2025}, // ~4.4m north
		{ID: "b2_2025", Kind: "photo", HasGPS: true, Lat: 37.42240, Lon: -122.08400, TakenAt: t2025}, // ~44m north
	}

	// MaxDistanceKm = 0.01 (10m), MaxTimeGapHrs = -1 (All time)
	groups := BuildGroups(items, Options{
		MaxDistanceKm: 0.01,
		MaxTimeGapHrs: -1,
		Template:      "{Place}",
		NoGPSMode:     "ignore",
	}, nil)

	if len(groups) != 2 {
		t.Fatalf("expected 2 groups (same building merged across 4.5 yrs, neighbor 44m away separate), got %d: %+v", len(groups), groups)
	}
	if len(groups[0].ItemIDs) != 2 || len(groups[1].ItemIDs) != 1 {
		t.Fatalf("unexpected group sizes: %d and %d", len(groups[0].ItemIDs), len(groups[1].ItemIDs))
	}
	// Sub-km fallback coordinates should use 4 decimal places so nearby buildings stay distinct
	if groups[0].FolderName == groups[1].FolderName {
		t.Fatalf("expected distinct high-precision fallback names, got %q", groups[0].FolderName)
	}
}
