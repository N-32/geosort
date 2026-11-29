package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Optional hooks used by unit tests to simulate cloud-only files on any OS.
var (
	testCloudDetector func(path string, logicalSize int64) (bool, string)
	testHydrateHook   func(ctx context.Context, path string) error
)

// MediaItem represents a scanned photo or video file with extracted metadata.
type MediaItem struct {
	ID          string    `json:"id"`
	Path        string    `json:"path"`
	RelPath     string    `json:"relPath"`
	Name        string    `json:"name"`
	Ext         string    `json:"ext"`
	Kind        string    `json:"kind"` // "photo" or "video"
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"modTime"`
	TakenAt     time.Time `json:"takenAt"`
	TakenUnix   int64     `json:"takenUnix"`
	DateSource  string    `json:"dateSource"` // "exif", "quicktime", "xmp", "mtime"
	HasGPS      bool      `json:"hasGps"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	Altitude    float64   `json:"altitude,omitempty"`
	HasAltitude bool      `json:"hasAltitude,omitempty"`
	CameraMake  string    `json:"cameraMake,omitempty"`
	CameraModel string    `json:"cameraModel,omitempty"`
	Orientation int       `json:"orientation"`
	Width       int       `json:"width,omitempty"`
	Height      int       `json:"height,omitempty"`
	CloudOnly   bool      `json:"cloudOnly"`            // True when file is online-only in OneDrive/Google Drive (not cached locally)
	CloudState  string    `json:"cloudState,omitempty"` // "local", "pinned", or "cloud"
	SortedTo    string    `json:"sortedTo,omitempty"`   // Relative folder if already sorted this session
}

// ScanResult summarizes a completed directory scan.
type ScanResult struct {
	RootDir    string      `json:"rootDir"`
	Recursive  bool        `json:"recursive"`
	ScannedAt  time.Time   `json:"scannedAt"`
	Duration   int64       `json:"durationMs"`
	Total      int         `json:"total"`
	Cached     int         `json:"cached"`
	CloudOnly  int         `json:"cloudOnly"`
	CloudBytes int64       `json:"cloudBytes"`
	WithGPS    int         `json:"withGps"`
	WithoutGPS int         `json:"withoutGps"`
	Photos     int         `json:"photos"`
	Videos     int         `json:"videos"`
	Items      []MediaItem `json:"items"`
}

// Supported media extensions mapped to kind.
var supportedExts = map[string]string{
	".jpg":  "photo",
	".jpeg": "photo",
	".png":  "photo",
	".heic": "photo",
	".heif": "photo",
	".webp": "photo",
	".gif":  "photo",
	".bmp":  "photo",
	".mp4":  "video",
	".mov":  "video",
	".m4v":  "video",
}

// IsSupportedExt reports whether a filename extension is handled by GeoSort.
func IsSupportedExt(ext string) (string, bool) {
	kind, ok := supportedExts[strings.ToLower(ext)]
	return kind, ok
}

// ItemID returns a deterministic short ID for a file path.
func ItemID(absPath string) string {
	h := sha256.Sum256([]byte(filepath.Clean(absPath)))
	return hex.EncodeToString(h[:8])
}

// ScanDirectory discovers and extracts metadata from all supported media files in rootDir.
// Cloud-only placeholders (OneDrive Files On-Demand / Google Drive Stream) are detected via
// OS file attributes and are NEVER opened during scan so no unwanted downloads are triggered.
func ScanDirectory(rootDir string, recursive bool, onProgress func(done, total int)) (*ScanResult, error) {
	start := time.Now()
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}

	type fileEntry struct {
		path string
		ext  string
		kind string
		info fs.FileInfo
	}

	var entries []fileEntry
	walkErr := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // Skip unreadable files/dirs gracefully
		}
		if d.IsDir() {
			name := d.Name()
			if path != absRoot {
				if !recursive {
					return filepath.SkipDir
				}
				// Skip hidden/system folders like .git, $RECYCLE.BIN, System Volume Information
				if strings.HasPrefix(name, ".") || strings.EqualFold(name, "$RECYCLE.BIN") || strings.EqualFold(name, "System Volume Information") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		kind, ok := supportedExts[ext]
		if !ok {
			return nil
		}
		// Skip macOS AppleDouble resource fork files (._IMG_001.jpg)
		if strings.HasPrefix(d.Name(), "._") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 {
			return nil
		}
		entries = append(entries, fileEntry{
			path: path,
			ext:  ext,
			kind: kind,
			info: info,
		})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	total := len(entries)
	items := make([]MediaItem, total)

	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > 8 {
		workers = 8
	}

	jobs := make(chan int, total)
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	var progMu sync.Mutex
	doneCount := 0

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				e := entries[idx]
				items[idx] = inspectFile(absRoot, e.path, e.ext, e.kind, e.info)
				if onProgress != nil {
					progMu.Lock()
					doneCount++
					c := doneCount
					progMu.Unlock()
					if c == total || c%25 == 0 {
						onProgress(c, total)
					}
				}
			}
		}()
	}
	wg.Wait()

	// Sort chronologically (oldest first, breaking ties by path)
	sort.Slice(items, func(i, j int) bool {
		if !items[i].TakenAt.Equal(items[j].TakenAt) {
			return items[i].TakenAt.Before(items[j].TakenAt)
		}
		return items[i].RelPath < items[j].RelPath
	})

	res := &ScanResult{
		RootDir:   absRoot,
		Recursive: recursive,
		ScannedAt: time.Now(),
		Duration:  time.Since(start).Milliseconds(),
		Total:     len(items),
		Items:     items,
	}
	for _, it := range items {
		if it.CloudOnly {
			res.CloudOnly++
			res.CloudBytes += it.Size
		} else {
			res.Cached++
			if it.HasGPS {
				res.WithGPS++
			} else {
				res.WithoutGPS++
			}
		}
		if it.Kind == "video" {
			res.Videos++
		} else {
			res.Photos++
		}
	}
	return res, nil
}

func inspectFile(rootDir, absPath, ext, kind string, info fs.FileInfo) MediaItem {
	rel, err := filepath.Rel(rootDir, absPath)
	if err != nil {
		rel = filepath.Base(absPath)
	}

	cloudOnly, cloudState := detectCloudStatus(absPath, info.Size())

	item := MediaItem{
		ID:          ItemID(absPath),
		Path:        absPath,
		RelPath:     filepath.ToSlash(rel),
		Name:        filepath.Base(absPath),
		Ext:         ext,
		Kind:        kind,
		Size:        info.Size(),
		ModTime:     info.ModTime(),
		TakenAt:     info.ModTime(),
		DateSource:  "mtime",
		Orientation: 1,
		CloudOnly:   cloudOnly,
		CloudState:  cloudState,
	}

	// Never open cloud-only placeholders during scan (prevents triggering OneDrive/Google Drive downloads!)
	if !cloudOnly {
		applyParsedMetadata(&item)
	}

	item.TakenUnix = item.TakenAt.Unix()
	return item
}

// HydrateAndInspect downloads a cloud-only file into the local OneDrive/Google Drive cache
// and then reads its EXIF/HEIC/MP4 GPS and capture date metadata.
func HydrateAndInspect(ctx context.Context, item MediaItem) (MediaItem, error) {
	if err := hydrateFile(ctx, item.Path); err != nil {
		return item, err
	}
	if info, err := os.Stat(item.Path); err == nil {
		item.Size = info.Size()
		item.ModTime = info.ModTime()
	}
	item.CloudOnly = false
	item.CloudState = "local"
	applyParsedMetadata(&item)
	item.TakenUnix = item.TakenAt.Unix()
	return item, nil
}

func applyParsedMetadata(item *MediaItem) {
	meta, err := ParseFileMetadata(item.Path, item.Ext, item.Size)
	if err != nil {
		return
	}
	item.HasGPS = meta.HasGPS
	item.Lat = meta.Lat
	item.Lon = meta.Lon
	item.Altitude = meta.Altitude
	item.HasAltitude = meta.HasAltitude
	item.CameraMake = meta.CameraMake
	item.CameraModel = meta.CameraModel
	if meta.Orientation >= 1 && meta.Orientation <= 8 {
		item.Orientation = meta.Orientation
	}
	item.Width = meta.Width
	item.Height = meta.Height
	if !meta.TakenAt.IsZero() {
		item.TakenAt = meta.TakenAt
		item.DateSource = meta.DateSource
	}
}

// ParseFileMetadata opens a media file and parses its EXIF/ISOBMFF/XMP metadata.
func ParseFileMetadata(absPath, ext string, size int64) (ParsedMeta, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return ParsedMeta{}, err
	}
	defer f.Close()

	if size <= 0 {
		if info, err := f.Stat(); err == nil {
			size = info.Size()
		}
	}

	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return ParseJPEG(f)
	case ".png":
		return ParsePNG(f)
	case ".heic", ".heif":
		return ParseHEIC(f, size)
	case ".mp4", ".mov", ".m4v":
		return ParseVideo(f, size)
	default:
		return ParsedMeta{Orientation: 1}, nil
	}
}
