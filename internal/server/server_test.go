package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"geosort/web"
)

func TestServerScanThumbSortUndoFlow(t *testing.T) {
	srcDir := t.TempDir()
	destDir := t.TempDir()

	// Create a small valid JPEG
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 107, B: 92, A: 255})
		}
	}
	var jpg bytes.Buffer
	_ = jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 90})
	if err := os.WriteFile(filepath.Join(srcDir, "sample.jpg"), jpg.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := New(Options{StaticFS: web.StaticFS()})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Scan directory
	scanBody, _ := json.Marshal(map[string]any{"dir": srcDir, "recursive": true})
	resp, err := http.Post(ts.URL+"/api/scan", "application/json", bytes.NewReader(scanBody))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("scan failed: err=%v status=%v", err, resp)
	}
	var scanResp struct {
		Scan struct {
			Total int `json:"total"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		} `json:"scan"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&scanResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if scanResp.Scan.Total != 1 {
		t.Fatalf("expected 1 scanned item, got %d", scanResp.Scan.Total)
	}
	itemID := scanResp.Scan.Items[0].ID

	// 2. Fetch thumbnail
	thumbResp, err := http.Get(ts.URL + "/api/thumb?id=" + itemID + "&size=120")
	if err != nil || thumbResp.StatusCode != 200 {
		t.Fatalf("thumb failed: err=%v status=%v", err, thumbResp)
	}
	if ct := thumbResp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("expected image/jpeg thumbnail, got %q", ct)
	}
	thumbResp.Body.Close()

	// 3. Copy to folder
	sortBody, _ := json.Marshal(map[string]any{
		"destRoot":     destDir,
		"action":       "copy",
		"conflictMode": "rename",
		"assignments":  []map[string]string{{"itemId": itemID, "subfolder": "Trip_Test"}},
	})
	sortResp, err := http.Post(ts.URL+"/api/sort", "application/json", bytes.NewReader(sortBody))
	if err != nil || sortResp.StatusCode != 200 {
		t.Fatalf("sort failed: err=%v status=%v", err, sortResp)
	}
	var sortData struct {
		Batch struct {
			ID        string `json:"id"`
			Transfers []struct {
				Dst string `json:"dst"`
			} `json:"transfers"`
		} `json:"batch"`
	}
	_ = json.NewDecoder(sortResp.Body).Decode(&sortData)
	sortResp.Body.Close()
	if len(sortData.Batch.Transfers) != 1 {
		t.Fatalf("expected 1 transfer")
	}
	if _, err := os.Stat(sortData.Batch.Transfers[0].Dst); err != nil {
		t.Fatalf("expected copied file at %s", sortData.Batch.Transfers[0].Dst)
	}

	// 4. Undo
	undoBody, _ := json.Marshal(map[string]string{"batchId": sortData.Batch.ID})
	undoResp, err := http.Post(ts.URL+"/api/undo", "application/json", bytes.NewReader(undoBody))
	if err != nil || undoResp.StatusCode != 200 {
		t.Fatalf("undo failed: err=%v status=%v", err, undoResp)
	}
	undoResp.Body.Close()
	if _, err := os.Stat(sortData.Batch.Transfers[0].Dst); !os.IsNotExist(err) {
		t.Fatalf("expected file removed after undo")
	}

	// 5. Static index.html serves cleanly
	idxResp, err := http.Get(ts.URL + "/")
	if err != nil || idxResp.StatusCode != 200 {
		t.Fatalf("index.html failed: err=%v status=%v", err, idxResp)
	}
	idxResp.Body.Close()
}
