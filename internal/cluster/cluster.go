package cluster

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"geosort/internal/media"
)

// Options controls spatial-temporal auto-grouping.
type Options struct {
	MaxDistanceKm  float64 `json:"maxDistanceKm"`  // Max distance between photos in the same group (supports down to 0.005 km = 5 m; default 25)
	MaxTimeGapHrs  float64 `json:"maxTimeGapHrs"`  // Max time gap in hours; < 0 means All Time (ignore date gap); 0 defaults to 72 (3 days)
	Template       string  `json:"template"`       // "{Date}_{Place}", "{Year}/{Date}_{Place}", "{Place}_{Date}", "{Year}-{Month}_{Place}", "{Place}"
	PlaceDetail    string  `json:"placeDetail"`    // "address" (street address + city, default) or "city"
	NoGPSMode      string  `json:"noGpsMode"`      // "match_time", "separate", "ignore"
	NoGPSWindowHrs float64 `json:"noGpsWindowHrs"` // Window for matching No-GPS items to nearest trip (default 6)
}

// Group represents a suggested folder of media items grouped by location and date.
type Group struct {
	ID            string    `json:"id"`
	HasGPS        bool      `json:"hasGps"`
	CenterLat     float64   `json:"centerLat"`
	CenterLon     float64   `json:"centerLon"`
	MinLat        float64   `json:"minLat"`
	MaxLat        float64   `json:"maxLat"`
	MinLon        float64   `json:"minLon"`
	MaxLon        float64   `json:"maxLon"`
	StartDate     time.Time `json:"startDate"`
	EndDate       time.Time `json:"endDate"`
	PlaceName     string    `json:"placeName"`
	PlaceResolved bool      `json:"placeResolved"`
	FolderName    string    `json:"folderName"`
	ItemIDs       []string  `json:"itemIds"`
	PreviewIDs    []string  `json:"previewIds"`
	PhotoCount    int       `json:"photoCount"`
	VideoCount    int       `json:"videoCount"`
	NoGPSMatched  int       `json:"noGpsMatched"`
}

// PlaceLookup resolves cached place names synchronously without network I/O.
type PlaceLookup func(lat, lon float64) (string, bool)

// BuildGroups clusters media items by space and time into suggested folders.
func BuildGroups(items []media.MediaItem, opts Options, cachedLookup PlaceLookup) []Group {
	if opts.MaxDistanceKm <= 0 {
		opts.MaxDistanceKm = 25
	}
	allTime := opts.MaxTimeGapHrs < 0
	if opts.MaxTimeGapHrs == 0 {
		opts.MaxTimeGapHrs = 72
	}
	if opts.Template == "" {
		opts.Template = "{Date}_{Place}"
	}
	if opts.NoGPSMode == "" {
		opts.NoGPSMode = "match_time"
	}
	if opts.NoGPSWindowHrs <= 0 {
		opts.NoGPSWindowHrs = 6
	}

	var gpsItems []media.MediaItem
	var noGPSItems []media.MediaItem
	for _, it := range items {
		if it.HasGPS {
			gpsItems = append(gpsItems, it)
		} else {
			noGPSItems = append(noGPSItems, it)
		}
	}

	sort.Slice(gpsItems, func(i, j int) bool {
		return gpsItems[i].TakenAt.Before(gpsItems[j].TakenAt)
	})
	sort.Slice(noGPSItems, func(i, j int) bool {
		return noGPSItems[i].TakenAt.Before(noGPSItems[j].TakenAt)
	})

	// Union-Find over GPS items sorted by time
	n := len(gpsItems)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}

	maxGap := time.Duration(opts.MaxTimeGapHrs * float64(time.Hour))
	// Fast latitude delta bounding-box pre-filter (1 deg lat ~ 110.574 km)
	latDegLimit := opts.MaxDistanceKm/110.574 + 1e-6

	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if !allTime && gpsItems[j].TakenAt.Sub(gpsItems[i].TakenAt) > maxGap {
				break
			}
			if math.Abs(gpsItems[j].Lat-gpsItems[i].Lat) > latDegLimit {
				continue
			}
			if HaversineKm(gpsItems[i].Lat, gpsItems[i].Lon, gpsItems[j].Lat, gpsItems[j].Lon) <= opts.MaxDistanceKm {
				union(i, j)
			}
		}
	}

	buckets := make(map[int][]media.MediaItem)
	for i := 0; i < n; i++ {
		root := find(i)
		buckets[root] = append(buckets[root], gpsItems[i])
	}

	highPrecision := opts.MaxDistanceKm < 1.0
	groups := make([]Group, 0, len(buckets))
	for _, list := range buckets {
		groups = append(groups, buildGPSGroup(list, opts.Template, highPrecision, cachedLookup))
	}

	// Sort GPS groups chronologically (newest first or oldest first? Chronological oldest->newest is clearest for trips)
	sort.Slice(groups, func(i, j int) bool {
		if !groups[i].StartDate.Equal(groups[j].StartDate) {
			return groups[i].StartDate.Before(groups[j].StartDate)
		}
		return len(groups[i].ItemIDs) > len(groups[j].ItemIDs)
	})

	// Handle No-GPS items
	var remainingNoGPS []media.MediaItem
	if opts.NoGPSMode == "match_time" && len(groups) > 0 {
		window := time.Duration(opts.NoGPSWindowHrs * float64(time.Hour))
		for _, it := range noGPSItems {
			bestIdx := -1
			bestDist := window + time.Second
			for gi := range groups {
				d := timeDistanceToRange(it.TakenAt, groups[gi].StartDate, groups[gi].EndDate)
				if d <= window && d < bestDist {
					bestDist = d
					bestIdx = gi
				}
			}
			if bestIdx >= 0 {
				groups[bestIdx].ItemIDs = append(groups[bestIdx].ItemIDs, it.ID)
				groups[bestIdx].NoGPSMatched++
				if it.Kind == "video" {
					groups[bestIdx].VideoCount++
				} else {
					groups[bestIdx].PhotoCount++
				}
				if len(groups[bestIdx].PreviewIDs) < 6 {
					groups[bestIdx].PreviewIDs = append(groups[bestIdx].PreviewIDs, it.ID)
				}
			} else {
				remainingNoGPS = append(remainingNoGPS, it)
			}
		}
	} else if opts.NoGPSMode == "separate" {
		remainingNoGPS = noGPSItems
	}

	// Group unmatched No-GPS items by YYYY-MM
	if len(remainingNoGPS) > 0 {
		monthMap := make(map[string][]media.MediaItem)
		var months []string
		for _, it := range remainingNoGPS {
			key := it.TakenAt.Format("2006-01")
			if _, ok := monthMap[key]; !ok {
				months = append(months, key)
			}
			monthMap[key] = append(monthMap[key], it)
		}
		sort.Strings(months)
		for _, m := range months {
			list := monthMap[m]
			g := Group{
				HasGPS:        false,
				StartDate:     list[0].TakenAt,
				EndDate:       list[len(list)-1].TakenAt,
				PlaceName:     "No Location",
				PlaceResolved: true,
				FolderName:    FormatFolderName(opts.Template, list[0].TakenAt, list[len(list)-1].TakenAt, "No_Location"),
			}
			for _, it := range list {
				g.ItemIDs = append(g.ItemIDs, it.ID)
				if it.Kind == "video" {
					g.VideoCount++
				} else {
					g.PhotoCount++
				}
			}
			g.PreviewIDs = pickPreviews(list, 6)
			groups = append(groups, g)
		}
	}

	// Assign stable IDs and ensure unique folder names
	usedNames := make(map[string]int)
	for i := range groups {
		groups[i].ID = fmt.Sprintf("grp-%03d", i+1)
		base := groups[i].FolderName
		key := strings.ToLower(base)
		if count, exists := usedNames[key]; exists {
			usedNames[key] = count + 1
			groups[i].FolderName = fmt.Sprintf("%s_%d", base, count+1)
		} else {
			usedNames[key] = 1
		}
	}

	return groups
}

func buildGPSGroup(list []media.MediaItem, template string, highPrecision bool, cachedLookup PlaceLookup) Group {
	sort.Slice(list, func(i, j int) bool {
		return list[i].TakenAt.Before(list[j].TakenAt)
	})

	minLat, maxLat := list[0].Lat, list[0].Lat
	minLon, maxLon := list[0].Lon, list[0].Lon
	var sumLat, sumSinLon, sumCosLon float64

	g := Group{
		HasGPS:    true,
		StartDate: list[0].TakenAt,
		EndDate:   list[len(list)-1].TakenAt,
		ItemIDs:   make([]string, 0, len(list)),
	}

	for _, it := range list {
		g.ItemIDs = append(g.ItemIDs, it.ID)
		if it.Kind == "video" {
			g.VideoCount++
		} else {
			g.PhotoCount++
		}
		if it.Lat < minLat {
			minLat = it.Lat
		}
		if it.Lat > maxLat {
			maxLat = it.Lat
		}
		if it.Lon < minLon {
			minLon = it.Lon
		}
		if it.Lon > maxLon {
			maxLon = it.Lon
		}
		sumLat += it.Lat
		lonRad := it.Lon * math.Pi / 180.0
		sumSinLon += math.Sin(lonRad)
		sumCosLon += math.Cos(lonRad)
	}

	n := float64(len(list))
	g.CenterLat = sumLat / n
	g.CenterLon = math.Atan2(sumSinLon/n, sumCosLon/n) * 180.0 / math.Pi
	g.MinLat, g.MaxLat = minLat, maxLat
	g.MinLon, g.MaxLon = minLon, maxLon
	g.PreviewIDs = pickPreviews(list, 6)

	place := FormatCoordsLabelPrecision(g.CenterLat, g.CenterLon, highPrecision)
	if cachedLookup != nil {
		if name, ok := cachedLookup(g.CenterLat, g.CenterLon); ok && name != "" {
			place = name
			g.PlaceResolved = true
		}
	}
	g.PlaceName = place
	g.FolderName = FormatFolderName(template, g.StartDate, g.EndDate, place)
	return g
}

func pickPreviews(list []media.MediaItem, maxCount int) []string {
	if len(list) <= maxCount {
		out := make([]string, len(list))
		for i, it := range list {
			out[i] = it.ID
		}
		return out
	}
	out := make([]string, 0, maxCount)
	step := float64(len(list)-1) / float64(maxCount-1)
	for i := 0; i < maxCount; i++ {
		idx := int(math.Round(float64(i) * step))
		if idx >= len(list) {
			idx = len(list) - 1
		}
		out = append(out, list[idx].ID)
	}
	return out
}

func timeDistanceToRange(t, start, end time.Time) time.Duration {
	if !t.Before(start) && !t.After(end) {
		return 0
	}
	if t.Before(start) {
		return start.Sub(t)
	}
	return t.Sub(end)
}

// FormatCoordsLabel produces a clean, readable coordinate fallback like "48.86N_2.35E".
func FormatCoordsLabel(lat, lon float64) string {
	return FormatCoordsLabelPrecision(lat, lon, false)
}

// FormatCoordsLabelPrecision formats fallback coordinates at 2 or 4 decimal places.
func FormatCoordsLabelPrecision(lat, lon float64, highPrecision bool) string {
	ns := "N"
	if lat < 0 {
		ns = "S"
		lat = -lat
	}
	ew := "E"
	if lon < 0 {
		ew = "W"
		lon = -lon
	}
	if highPrecision {
		return fmt.Sprintf("%.4f%s_%.4f%s", lat, ns, lon, ew)
	}
	return fmt.Sprintf("%.2f%s_%.2f%s", lat, ns, lon, ew)
}

// FormatFolderName renders a folder template safely for Windows & POSIX filesystems.
func FormatFolderName(template string, start, end time.Time, place string) string {
	if template == "" {
		template = "{Date}_{Place}"
	}
	cleanPlace := SanitizeSegment(place)
	if cleanPlace == "" {
		cleanPlace = "Unknown"
	}

	dateStr := start.Format("2006-01-02")
	if start.Format("2006-01-02") != end.Format("2006-01-02") {
		if start.Format("2006-01") == end.Format("2006-01") {
			dateStr = fmt.Sprintf("%s_to_%s", start.Format("2006-01-02"), end.Format("02"))
		} else {
			dateStr = fmt.Sprintf("%s_to_%s", start.Format("2006-01-02"), end.Format("2006-01-02"))
		}
	}

	replacer := strings.NewReplacer(
		"{Date}", dateStr,
		"{StartDate}", start.Format("2006-01-02"),
		"{Year}", start.Format("2006"),
		"{Month}", start.Format("01"),
		"{Place}", cleanPlace,
	)
	out := replacer.Replace(template)
	return strings.Trim(out, "/\\ ")
}

// SanitizeSegment cleans a folder name component for Windows compatibility.
func SanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	repl := strings.NewReplacer(
		", ", "_",
		",", "_",
		" / ", "-",
		"/", "-",
		"\\", "-",
		":", "-",
		"*", "",
		"?", "",
		"\"", "",
		"<", "",
		">", "",
		"|", "",
	)
	s = repl.Replace(s)
	s = strings.Join(strings.Fields(s), "_")
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	return strings.Trim(s, "._- ")
}

// HaversineKm returns great-circle distance in kilometers between two lat/lon points.
func HaversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadiusKm = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180.0
	dLon := (lon2 - lon1) * math.Pi / 180.0
	lat1R := lat1 * math.Pi / 180.0
	lat2R := lat2 * math.Pi / 180.0

	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1R)*math.Cos(lat2R)*math.Sin(dLon/2)*math.Sin(dLon/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadiusKm * c
}
