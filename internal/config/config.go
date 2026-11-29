package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Settings stores persistent user preferences across launches.
type Settings struct {
	LastSourceDir string   `json:"lastSourceDir"`
	DestBaseDir   string   `json:"destBaseDir"`
	DefaultAction string   `json:"defaultAction"` // "copy" or "move"
	ConflictMode  string   `json:"conflictMode"`  // "rename" or "skip"
	Recursive     bool     `json:"recursive"`
	MapLayer      string   `json:"mapLayer"`      // "osm", "esri-street", "esri-topo", "esri-satellite", "opentopo", "custom"
	CustomTileURL string   `json:"customTileUrl"` // Optional custom {z}/{x}/{y} tile URL
	ChunkCount    int      `json:"chunkCount"`    // Default cloud download chunk count (e.g. 25)
	RecentSources []string `json:"recentSources"`
	RecentTargets []string `json:"recentTargets"`
}

// Store manages reading and writing app settings and locating app data directories.
type Store struct {
	dataDir    string
	configPath string
	mu         sync.RWMutex
	settings   Settings
}

// NewStore initializes the configuration store in the OS user config directory.
func NewStore() *Store {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dataDir := filepath.Join(base, "GeoSort")
	_ = os.MkdirAll(dataDir, 0o755)

	s := &Store{
		dataDir:    dataDir,
		configPath: filepath.Join(dataDir, "config.json"),
		settings: Settings{
			DefaultAction: "copy",
			ConflictMode:  "rename",
			Recursive:     true,
			MapLayer:      "osm",
			ChunkCount:    25,
		},
	}
	s.load()
	return s
}

// DataDir returns the persistent directory for cache, geocode DB, and undo history.
func (s *Store) DataDir() string {
	return s.dataDir
}

// Get returns a copy of current settings.
func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.settings
	cp.RecentSources = append([]string(nil), s.settings.RecentSources...)
	cp.RecentTargets = append([]string(nil), s.settings.RecentTargets...)
	return cp
}

// Update applies a mutation function and persists settings to disk.
func (s *Store) Update(fn func(*Settings)) Settings {
	s.mu.Lock()
	fn(&s.settings)
	if s.settings.DefaultAction != "move" {
		s.settings.DefaultAction = "copy"
	}
	if s.settings.ConflictMode != "skip" {
		s.settings.ConflictMode = "rename"
	}
	if s.settings.MapLayer == "" || s.settings.MapLayer == "voyager" {
		s.settings.MapLayer = "osm"
	}
	if s.settings.ChunkCount <= 0 {
		s.settings.ChunkCount = 25
	}
	cp := s.settings
	cp.RecentSources = append([]string(nil), s.settings.RecentSources...)
	cp.RecentTargets = append([]string(nil), s.settings.RecentTargets...)
	s.mu.Unlock()
	s.save()
	return cp
}

// AddRecentSource records a source folder at the front of the recent list.
func (s *Store) AddRecentSource(dir string) {
	dir = filepath.Clean(dir)
	s.Update(func(st *Settings) {
		st.LastSourceDir = dir
		st.RecentSources = prependUnique(st.RecentSources, dir, 8)
	})
}

// AddRecentTarget records a subfolder name or destination at the front of the recent list.
func (s *Store) AddRecentTarget(destBase, subFolder string) {
	s.Update(func(st *Settings) {
		if destBase != "" {
			st.DestBaseDir = filepath.Clean(destBase)
		}
		if subFolder != "" {
			st.RecentTargets = prependUnique(st.RecentTargets, subFolder, 12)
		}
	})
}

func prependUnique(list []string, val string, maxLen int) []string {
	out := make([]string, 0, maxLen)
	out = append(out, val)
	for _, existing := range list {
		if strings.EqualFold(existing, val) {
			continue
		}
		out = append(out, existing)
		if len(out) >= maxLen {
			break
		}
	}
	return out
}

func (s *Store) load() {
	data, err := os.ReadFile(s.configPath)
	if err != nil {
		return
	}
	var st Settings
	if err := json.Unmarshal(data, &st); err == nil {
		if st.DefaultAction == "" {
			st.DefaultAction = "copy"
		}
		if st.ConflictMode == "" {
			st.ConflictMode = "rename"
		}
		if st.MapLayer == "" || st.MapLayer == "voyager" {
			st.MapLayer = "osm"
		}
		if st.ChunkCount <= 0 {
			st.ChunkCount = 25
		}
		s.settings = st
	}
}

func (s *Store) save() {
	s.mu.RLock()
	data, err := json.MarshalIndent(s.settings, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return
	}
	_ = os.WriteFile(s.configPath, data, 0o644)
}
