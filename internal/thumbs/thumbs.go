package thumbs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"geosort/internal/media"
)

// Cache manages fast on-disk and in-memory thumbnail generation.
type Cache struct {
	dir        string
	mu         sync.Mutex
	inFlight   map[string]*sync.WaitGroup
	hasFFmpeg  bool
	ffmpegPath string
}

// NewCache creates a thumbnail cache stored in cacheDir.
func NewCache(cacheDir string) *Cache {
	_ = os.MkdirAll(cacheDir, 0o755)
	ffPath, err := exec.LookPath("ffmpeg")
	return &Cache{
		dir:        cacheDir,
		inFlight:   make(map[string]*sync.WaitGroup),
		hasFFmpeg:  err == nil,
		ffmpegPath: ffPath,
	}
}

// Get returns JPEG bytes for the requested media item at approximately maxDim pixels.
func (c *Cache) Get(item media.MediaItem, maxDim int) ([]byte, error) {
	if maxDim < 96 {
		maxDim = 96
	}
	if maxDim > 1200 {
		maxDim = 1200
	}

	key := cacheKey(item.Path, item.Size, item.ModTime.Unix(), maxDim)
	cacheFile := filepath.Join(c.dir, key+".jpg")

	if data, err := os.ReadFile(cacheFile); err == nil && len(data) > 0 {
		return data, nil
	}

	// Deduplicate concurrent requests for the same thumbnail
	c.mu.Lock()
	if wg, exists := c.inFlight[key]; exists {
		c.mu.Unlock()
		wg.Wait()
		if data, err := os.ReadFile(cacheFile); err == nil && len(data) > 0 {
			return data, nil
		}
	} else {
		wg = &sync.WaitGroup{}
		wg.Add(1)
		c.inFlight[key] = wg
		c.mu.Unlock()
		defer func() {
			wg.Done()
			c.mu.Lock()
			delete(c.inFlight, key)
			c.mu.Unlock()
		}()
	}

	data, err := c.generate(item, maxDim)
	if err != nil {
		return nil, err
	}
	_ = os.WriteFile(cacheFile, data, 0o644)
	return data, nil
}

func cacheKey(path string, size, mtime int64, maxDim int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%d", path, size, mtime, maxDim)))
	return hex.EncodeToString(h[:12])
}

func (c *Cache) generate(item media.MediaItem, maxDim int) ([]byte, error) {
	ext := strings.ToLower(item.Ext)

	// 1. Standard Go-decodable photos (JPEG, PNG, GIF)
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif":
		// For small thumbnails of large JPEGs, check if we can decode & resize cleanly
		if data, err := renderStandardImage(item.Path, item.Orientation, maxDim); err == nil {
			return data, nil
		}
	}

	// 2. HEIC/HEIF: try Windows native shell thumbnail first (full resolution HEVC via WIC/Explorer),
	//    then embedded EXIF JPEG thumbnail, then ffmpeg fallback.
	if ext == ".heic" || ext == ".heif" {
		if data, err := nativeShellThumbnail(item.Path, maxDim); err == nil && len(data) > 0 {
			return data, nil
		}
		if meta, err := media.ParseFileMetadata(item.Path, ext, item.Size); err == nil && len(meta.ThumbBytes) > 0 {
			if data, err := resizeJPEGBytes(meta.ThumbBytes, item.Orientation, maxDim); err == nil {
				return data, nil
			}
			return meta.ThumbBytes, nil
		}
		if c.hasFFmpeg {
			if data, err := c.ffmpegThumb(item.Path, maxDim, false); err == nil {
				return data, nil
			}
		}
		return nil, errors.New("HEIC preview requires Windows HEIF Image Extensions or embedded thumbnail")
	}

	// 3. Videos (MP4, MOV, M4V): Windows Shell thumbnail first, then ffmpeg fallback.
	if item.Kind == "video" {
		if data, err := nativeShellThumbnail(item.Path, maxDim); err == nil && len(data) > 0 {
			return data, nil
		}
		if c.hasFFmpeg {
			if data, err := c.ffmpegThumb(item.Path, maxDim, true); err == nil {
				return data, nil
			}
		}
		return nil, errors.New("video thumbnail unavailable")
	}

	// 4. Other formats (WebP, BMP): try Windows shell thumbnail, then ffmpeg
	if data, err := nativeShellThumbnail(item.Path, maxDim); err == nil && len(data) > 0 {
		return data, nil
	}
	if c.hasFFmpeg {
		if data, err := c.ffmpegThumb(item.Path, maxDim, false); err == nil {
			return data, nil
		}
	}
	return nil, errors.New("unsupported thumbnail format")
}

func renderStandardImage(path string, orientation, maxDim int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	img = applyOrientation(img, orientation)
	resized := resizeBilinear(img, maxDim)
	return encodeJPEG(resized, 82)
}

func resizeJPEGBytes(raw []byte, orientation, maxDim int) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	img = applyOrientation(img, orientation)
	resized := resizeBilinear(img, maxDim)
	return encodeJPEG(resized, 82)
}

func (c *Cache) ffmpegThumb(path string, maxDim int, isVideo bool) ([]byte, error) {
	args := []string{"-hide_banner", "-loglevel", "error"}
	if isVideo {
		args = append(args, "-ss", "00:00:00.5")
	}
	scale := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", maxDim, maxDim)
	args = append(args, "-i", path, "-frames:v", "1", "-vf", scale, "-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "4", "pipe:1")
	cmd := exec.Command(c.ffmpegPath, args...)
	out, err := cmd.Output()
	if err != nil || len(out) < 100 {
		return nil, errors.New("ffmpeg thumbnail failed")
	}
	return out, nil
}

func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// applyOrientation rotates/flips an image according to EXIF Orientation (1..8).
func applyOrientation(src image.Image, orientation int) image.Image {
	if orientation <= 1 || orientation > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.NRGBA
	switch orientation {
	case 2: // Flip horizontal
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 3: // Rotate 180
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 4: // Flip vertical
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 5: // Transpose
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 6: // Rotate 90 CW
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 7: // Transverse
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 8: // Rotate 270 CW (90 CCW)
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	default:
		return src
	}
	return dst
}

// resizeBilinear scales src down to fit within maxDim x maxDim while preserving aspect ratio.
func resizeBilinear(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 || (srcW <= maxDim && srcH <= maxDim) {
		return src
	}

	var dstW, dstH int
	if srcW >= srcH {
		dstW = maxDim
		dstH = max(1, int(math.Round(float64(srcH)*float64(maxDim)/float64(srcW))))
	} else {
		dstH = maxDim
		dstW = max(1, int(math.Round(float64(srcW)*float64(maxDim)/float64(srcH))))
	}

	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		fy := sy - float64(y0)

		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			fx := sx - float64(x0)

			c00 := toNRGBA(src.At(b.Min.X+x0, b.Min.Y+y0))
			c10 := toNRGBA(src.At(b.Min.X+x1, b.Min.Y+y0))
			c01 := toNRGBA(src.At(b.Min.X+x0, b.Min.Y+y1))
			c11 := toNRGBA(src.At(b.Min.X+x1, b.Min.Y+y1))

			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy

			r := uint8(math.Round(float64(c00.R)*w00 + float64(c10.R)*w10 + float64(c01.R)*w01 + float64(c11.R)*w11))
			g := uint8(math.Round(float64(c00.G)*w00 + float64(c10.G)*w10 + float64(c01.G)*w01 + float64(c11.G)*w11))
			bl := uint8(math.Round(float64(c00.B)*w00 + float64(c10.B)*w10 + float64(c01.B)*w01 + float64(c11.B)*w11))
			dst.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: bl, A: 255})
		}
	}
	return dst
}

func toNRGBA(c color.Color) color.NRGBA {
	return color.NRGBAModel.Convert(c).(color.NRGBA)
}
