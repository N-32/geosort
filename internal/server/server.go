package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"geosort/internal/cluster"
	"geosort/internal/config"
	"geosort/internal/geocode"
	"geosort/internal/media"
	"geosort/internal/ops"
	"geosort/internal/platform"
	"geosort/internal/thumbs"
	"geosort/internal/tiles"
	"geosort/internal/version"
)

// Server hosts the embedded web UI and local JSON API.
type Server struct {
	cfg      *config.Store
	thumbs   *thumbs.Cache
	tiles    *tiles.Proxy
	geocoder *geocode.ReverseGeocoder
	opsMgr   *ops.Manager
	staticFS fs.FS

	mu         sync.RWMutex
	scan       *media.ScanResult
	itemsByID  map[string]*media.MediaItem
	initialDir string

	autoExit      bool
	shutdownFn    func()
	activeClients atomic.Int32
	everConnected atomic.Bool
	exitTimerMu   sync.Mutex
	exitTimer     *time.Timer
}

// Options configures the HTTP server.
type Options struct {
	StaticFS   fs.FS
	InitialDir string
	AutoExit   bool
	ShutdownFn func()
}

// New constructs the GeoSort server and its backing services.
func New(opts Options) *Server {
	cfg := config.NewStore()
	dataDir := cfg.DataDir()
	st := cfg.Get()

	s := &Server{
		cfg:        cfg,
		thumbs:     thumbs.NewCache(filepath.Join(dataDir, "thumbs")),
		tiles:      tiles.NewProxy(filepath.Join(dataDir, "tiles"), st.CustomTileURL),
		geocoder:   geocode.New(filepath.Join(dataDir, "geocode_cache.json")),
		opsMgr:     ops.NewManager(filepath.Join(dataDir, "history.json")),
		staticFS:   opts.StaticFS,
		itemsByID:  make(map[string]*media.MediaItem),
		initialDir: opts.InitialDir,
		autoExit:   opts.AutoExit,
		shutdownFn: opts.ShutdownFn,
	}
	return s
}

// Handler builds the HTTP router for API endpoints and static UI files.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/map-info", s.handleMapInfo)
	mux.HandleFunc("/api/tiles/clear", s.handleTilesClear)
	mux.HandleFunc("/api/tiles/", s.tiles.ServeTile)
	mux.HandleFunc("/api/pick-folder", s.handlePickFolder)
	mux.HandleFunc("/api/browse", s.handleBrowse)
	mux.HandleFunc("/api/scan", s.handleScan)
	mux.HandleFunc("/api/hydrate", s.handleHydrate)
	mux.HandleFunc("/api/thumb", s.handleThumb)
	mux.HandleFunc("/api/media", s.handleMedia)
	mux.HandleFunc("/api/cluster", s.handleCluster)
	mux.HandleFunc("/api/geocode", s.handleGeocode)
	mux.HandleFunc("/api/sort", s.handleSort)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/undo", s.handleUndo)
	mux.HandleFunc("/api/reveal", s.handleReveal)
	mux.HandleFunc("/api/open", s.handleOpen)
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/shutdown", s.handleShutdown)

	fileServer := http.FileServer(http.FS(s.staticFS))
	mux.Handle("/", fileServer)

	return mux
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	scanCopy := s.scan
	initialDir := s.initialDir
	s.mu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"os":           runtime.GOOS,
		"version":      version.Info(),
		"settings":     s.cfg.Get(),
		"quickFolders": platform.QuickFolders(),
		"initialDir":   initialDir,
		"scan":         scanCopy,
		"history":      s.opsMgr.History(),
		"mapProviders": s.tiles.Providers(),
		"tileCache":    s.tiles.Stats(),
	})
}

func (s *Server) handleMapInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers":     s.tiles.Providers(),
		"tileCache":     s.tiles.Stats(),
		"customTileUrl": s.tiles.CustomURL(),
	})
}

func (s *Server) handleTilesClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.tiles.ClearCache(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"tileCache": s.tiles.Stats(),
	})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		DestBaseDir   *string `json:"destBaseDir"`
		DefaultAction *string `json:"defaultAction"`
		ConflictMode  *string `json:"conflictMode"`
		Recursive     *bool   `json:"recursive"`
		MapLayer      *string `json:"mapLayer"`
		CustomTileURL *string `json:"customTileUrl"`
		ChunkCount    *int    `json:"chunkCount"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	updated := s.cfg.Update(func(st *config.Settings) {
		if req.DestBaseDir != nil {
			st.DestBaseDir = strings.TrimSpace(*req.DestBaseDir)
		}
		if req.DefaultAction != nil {
			st.DefaultAction = *req.DefaultAction
		}
		if req.ConflictMode != nil {
			st.ConflictMode = *req.ConflictMode
		}
		if req.Recursive != nil {
			st.Recursive = *req.Recursive
		}
		if req.MapLayer != nil {
			st.MapLayer = strings.TrimSpace(*req.MapLayer)
		}
		if req.CustomTileURL != nil {
			st.CustomTileURL = strings.TrimSpace(*req.CustomTileURL)
			s.tiles.SetCustomURL(st.CustomTileURL)
		}
		if req.ChunkCount != nil && *req.ChunkCount > 0 {
			st.ChunkCount = *req.ChunkCount
		}
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":     updated,
		"mapProviders": s.tiles.Providers(),
	})
}

func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Title      string `json:"title"`
		InitialDir string `json:"initialDir"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	path, err := platform.PickFolder(req.Title, req.InitialDir)
	if err != nil {
		if err.Error() == "canceled" {
			writeJSON(w, http.StatusOK, map[string]any{"canceled": true})
			return
		}
		if err.Error() == "native_picker_unavailable" {
			writeJSON(w, http.StatusOK, map[string]any{"fallback": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"fallback": true, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path})
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = home
	}
	dirs, parent, err := platform.ListSubDirs(dir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	abs, _ := filepath.Abs(dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"dir":          abs,
		"parent":       parent,
		"subDirs":      dirs,
		"quickFolders": platform.QuickFolders(),
	})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Dir       string `json:"dir"`
		Recursive *bool  `json:"recursive"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	dir := strings.TrimSpace(req.Dir)
	if dir == "" {
		writeErr(w, http.StatusBadRequest, "folder path is required")
		return
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("folder not found: %s", dir))
		return
	}

	recursive := true
	if req.Recursive != nil {
		recursive = *req.Recursive
	}

	res, err := media.ScanDirectory(dir, recursive, nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.mu.Lock()
	s.scan = res
	s.itemsByID = make(map[string]*media.MediaItem, len(res.Items))
	for i := range res.Items {
		s.itemsByID[res.Items[i].ID] = &res.Items[i]
	}
	s.mu.Unlock()

	s.cfg.AddRecentSource(res.RootDir)
	s.cfg.Update(func(st *config.Settings) {
		st.Recursive = recursive
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"scan":     res,
		"settings": s.cfg.Get(),
	})
}

// handleHydrate downloads one cloud-only (OneDrive / Google Drive) file into the local cache,
// extracts its EXIF/HEIC/MP4 GPS & capture date metadata, and updates server state.
func (s *Server) handleHydrate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ItemID string `json:"itemId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	item, ok := s.getItem(req.ItemID)
	if !ok {
		writeErr(w, http.StatusNotFound, "item not found")
		return
	}

	updated, err := media.HydrateAndInspect(r.Context(), item)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("download failed: %v", err))
		return
	}

	s.mu.Lock()
	if ptr, exists := s.itemsByID[updated.ID]; exists {
		*ptr = updated
	}
	s.recomputeScanCountsLocked()
	summary := map[string]any{}
	if s.scan != nil {
		summary = map[string]any{
			"total":      s.scan.Total,
			"cached":     s.scan.Cached,
			"cloudOnly":  s.scan.CloudOnly,
			"cloudBytes": s.scan.CloudBytes,
			"withGps":    s.scan.WithGPS,
			"withoutGps": s.scan.WithoutGPS,
		}
	}
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"item":    updated,
		"summary": summary,
	})
}

func (s *Server) recomputeScanCountsLocked() {
	if s.scan == nil {
		return
	}
	var cached, cloudOnly, withGPS, withoutGPS int
	var cloudBytes int64
	for _, it := range s.scan.Items {
		if it.CloudOnly {
			cloudOnly++
			cloudBytes += it.Size
		} else {
			cached++
			if it.HasGPS {
				withGPS++
			} else {
				withoutGPS++
			}
		}
	}
	s.scan.Cached = cached
	s.scan.CloudOnly = cloudOnly
	s.scan.CloudBytes = cloudBytes
	s.scan.WithGPS = withGPS
	s.scan.WithoutGPS = withoutGPS
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sizeStr := r.URL.Query().Get("size")
	maxDim := 260
	if v, err := strconv.Atoi(sizeStr); err == nil && v >= 64 && v <= 1200 {
		maxDim = v
	}

	item, ok := s.getItem(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// Never trigger an accidental cloud download just to draw a thumbnail
	if item.CloudOnly {
		http.Error(w, "cloud-only file", http.StatusConflict)
		return
	}

	data, err := s.thumbs.Get(item, maxDim)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	item, ok := s.getItem(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if item.CloudOnly {
		http.Error(w, "cloud-only file (download it first from the Cloud tab)", http.StatusConflict)
		return
	}
	// http.ServeFile automatically supports Range headers for smooth MP4/MOV video playback.
	http.ServeFile(w, r, item.Path)
}

func (s *Server) handleCluster(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ItemIDs []string        `json:"itemIds"`
		Options cluster.Options `json:"options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Only cluster locally cached items (never uncached cloud-only placeholders)
	rawItems := s.collectItems(req.ItemIDs)
	cachedItems := make([]media.MediaItem, 0, len(rawItems))
	for _, it := range rawItems {
		if !it.CloudOnly {
			cachedItems = append(cachedItems, it)
		}
	}
	lookupFn := s.geocoder.LookupBestCached
	if req.Options.PlaceDetail == "city" {
		lookupFn = s.geocoder.LookupShortCached
	}
	groups := cluster.BuildGroups(cachedItems, req.Options, lookupFn)
	writeJSON(w, http.StatusOK, map[string]any{
		"groups": groups,
	})
}

func (s *Server) handleGeocode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	info, err := s.geocoder.Reverse(ctx, req.Lat, req.Lon)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		DestRoot     string `json:"destRoot"`
		Action       string `json:"action"`       // "copy" or "move"
		ConflictMode string `json:"conflictMode"` // "rename" or "skip"
		Description  string `json:"description"`
		SkipCloud    *bool  `json:"skipCloud"` // Defaults to true so sorting never auto-downloads cloud placeholders
		Assignments  []struct {
			ItemID    string `json:"itemId"`
			Subfolder string `json:"subfolder"`
		} `json:"assignments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Assignments) == 0 {
		writeErr(w, http.StatusBadRequest, "no photos selected")
		return
	}
	skipCloud := true
	if req.SkipCloud != nil {
		skipCloud = *req.SkipCloud
	}

	plan := make([]ops.PlanItem, 0, len(req.Assignments))
	subByID := make(map[string]string, len(req.Assignments))
	var firstSub string
	skippedCloud := 0
	for _, a := range req.Assignments {
		item, ok := s.getItem(a.ItemID)
		if !ok {
			continue
		}
		if skipCloud && item.CloudOnly {
			skippedCloud++
			continue
		}
		plan = append(plan, ops.PlanItem{
			ItemID:    item.ID,
			SrcPath:   item.Path,
			Subfolder: a.Subfolder,
		})
		subByID[item.ID] = a.Subfolder
		if firstSub == "" {
			firstSub = a.Subfolder
		}
	}
	if len(plan) == 0 {
		if skippedCloud > 0 {
			writeErr(w, http.StatusBadRequest, "selected files are cloud-only — download them in chunks from the Cloud tab first")
			return
		}
		writeErr(w, http.StatusBadRequest, "none of the selected files are available")
		return
	}

	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("%s %d item(s) to %s", strings.ToUpper(req.Action[:1])+req.Action[1:], len(plan), firstSub)
	}

	batch, err := s.opsMgr.Execute(req.DestRoot, req.Action, req.ConflictMode, desc, plan)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	batch.Skipped += skippedCloud

	// Update in-memory items so the UI immediately reflects sorted status or new moved paths
	s.mu.Lock()
	for _, tr := range batch.Transfers {
		if it, ok := s.itemsByID[tr.ItemID]; ok {
			it.SortedTo = subByID[tr.ItemID]
			if tr.Action == "move" {
				it.Path = tr.Dst
			}
		}
	}
	s.mu.Unlock()

	s.cfg.AddRecentTarget(batch.DestRoot, firstSub)
	s.cfg.Update(func(st *config.Settings) {
		st.DefaultAction = req.Action
		st.ConflictMode = req.ConflictMode
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"batch":    batch,
		"history":  s.opsMgr.History(),
		"settings": s.cfg.Get(),
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"history": s.opsMgr.History(),
	})
}

func (s *Server) handleUndo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		BatchID string `json:"batchId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	batch, reverted, errs, err := s.opsMgr.Undo(req.BatchID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Restore in-memory item paths & clear SortedTo badge
	s.mu.Lock()
	for _, tr := range batch.Transfers {
		if it, ok := s.itemsByID[tr.ItemID]; ok {
			it.SortedTo = ""
			if tr.Action == "move" {
				it.Path = tr.Src
			}
		}
	}
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"batch":    batch,
		"reverted": reverted,
		"errors":   errs,
		"history":  s.opsMgr.History(),
	})
}

func (s *Server) handleReveal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ItemID string `json:"itemId"`
		Path   string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(req.Path)
	if req.ItemID != "" {
		if it, ok := s.getItem(req.ItemID); ok {
			target = it.Path
		}
	}
	if target == "" {
		writeErr(w, http.StatusBadRequest, "path or itemId required")
		return
	}
	if err := platform.RevealInExplorer(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ItemID string `json:"itemId"`
		Path   string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(req.Path)
	if req.ItemID != "" {
		if it, ok := s.getItem(req.ItemID); ok {
			target = it.Path
		}
	}
	if target == "" {
		writeErr(w, http.StatusBadRequest, "path or itemId required")
		return
	}
	if err := platform.OpenFile(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	s.everConnected.Store(true)
	s.activeClients.Add(1)
	s.cancelExitTimer()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: ok\n\n")
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	defer func() {
		remaining := s.activeClients.Add(-1)
		if remaining <= 0 && s.autoExit && s.everConnected.Load() {
			s.scheduleExitTimer(8 * time.Second)
		}
	}()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if s.shutdownFn != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			s.shutdownFn()
		}()
	}
}

func (s *Server) cancelExitTimer() {
	s.exitTimerMu.Lock()
	if s.exitTimer != nil {
		s.exitTimer.Stop()
		s.exitTimer = nil
	}
	s.exitTimerMu.Unlock()
}

func (s *Server) scheduleExitTimer(d time.Duration) {
	s.exitTimerMu.Lock()
	if s.exitTimer != nil {
		s.exitTimer.Stop()
	}
	s.exitTimer = time.AfterFunc(d, func() {
		if s.activeClients.Load() <= 0 && s.shutdownFn != nil {
			s.shutdownFn()
		}
	})
	s.exitTimerMu.Unlock()
}

func (s *Server) getItem(id string) (media.MediaItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.itemsByID[id]
	if !ok {
		return media.MediaItem{}, false
	}
	return *it, true
}

func (s *Server) collectItems(ids []string) []media.MediaItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(ids) == 0 {
		if s.scan == nil {
			return nil
		}
		out := make([]media.MediaItem, len(s.scan.Items))
		copy(out, s.scan.Items)
		return out
	}
	out := make([]media.MediaItem, 0, len(ids))
	for _, id := range ids {
		if it, ok := s.itemsByID[id]; ok {
			out = append(out, *it)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
