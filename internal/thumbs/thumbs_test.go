package thumbs

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"geosort/internal/media"
)

func TestResizeAndEXIFOrientation(t *testing.T) {
	// 240x120 landscape image with EXIF Orientation 6 (90 CW) should rotate to 120x240 and scale to 60x120
	src := image.NewRGBA(image.Rect(0, 0, 240, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 240; x++ {
			src.Set(x, y, color.RGBA{R: uint8(x), G: 100, B: uint8(y * 2), A: 255})
		}
	}
	imgPath := filepath.Join(t.TempDir(), "portrait_exif.jpg")
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	cache := NewCache(t.TempDir())
	item := media.MediaItem{
		ID:          "t1",
		Path:        imgPath,
		Ext:         ".jpg",
		Kind:        "photo",
		Size:        int64(buf.Len()),
		ModTime:     time.Now(),
		Orientation: 6,
	}

	thumbBytes, err := cache.Get(item, 120)
	if err != nil {
		t.Fatalf("cache.Get failed: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(thumbBytes))
	if err != nil {
		t.Fatalf("failed to decode generated thumbnail: %v", err)
	}
	b := decoded.Bounds()
	if b.Dx() != 60 || b.Dy() != 120 {
		t.Fatalf("expected rotated 60x120 portrait thumbnail, got %dx%d", b.Dx(), b.Dy())
	}
}
