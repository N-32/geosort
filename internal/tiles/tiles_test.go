package tiles

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuiltinProvidersNoCartoOrAPIKeyRequired(t *testing.T) {
	if len(BuiltinProviders) < 4 {
		t.Fatalf("expected at least 4 built-in free providers")
	}
	for _, p := range BuiltinProviders {
		if strings.Contains(strings.ToLower(p.SourceURL), "carto") {
			t.Fatalf("Carto tile provider should not be included: %s", p.SourceURL)
		}
		if !strings.Contains(strings.ToLower(p.APIKeyInfo), "none") {
			t.Fatalf("expected free zero-API-key provider, got %q for %s", p.APIKeyInfo, p.ID)
		}
	}
}

func TestTileProxyValidationAndCustomCache(t *testing.T) {
	// Mock upstream PNG tile server
	pngHeader := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, make([]byte, 128)...)
	hits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !strings.Contains(r.Header.Get("User-Agent"), "GeoSort-Desktop") {
			t.Errorf("expected GeoSort User-Agent, got %q", r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngHeader)
	}))
	defer upstream.Close()

	cacheDir := t.TempDir()
	proxy := NewProxy(cacheDir, "")
	// Point "osm" provider in this test instance at our mock upstream
	osm := proxy.providersByID["osm"]
	osm.urlTemplate = upstream.URL + "/{z}/{x}/{y}.png"
	proxy.providersByID["osm"] = osm

	// 1. First fetch -> cache MISS
	req1 := httptest.NewRequest(http.MethodGet, "/api/tiles/osm/2/1/1.png", nil)
	rec1 := httptest.NewRecorder()
	proxy.ServeTile(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Tile-Cache") != "MISS" {
		t.Fatalf("expected 200 MISS, got %d %q", rec1.Code, rec1.Header().Get("X-Tile-Cache"))
	}

	// 2. Second fetch -> cache HIT (upstream not called again!)
	req2 := httptest.NewRequest(http.MethodGet, "/api/tiles/osm/2/1/1.png", nil)
	rec2 := httptest.NewRecorder()
	proxy.ServeTile(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Tile-Cache") != "HIT" {
		t.Fatalf("expected 200 HIT, got %d %q", rec2.Code, rec2.Header().Get("X-Tile-Cache"))
	}
	if hits != 1 {
		t.Fatalf("expected exactly 1 upstream request, got %d", hits)
	}

	// 3. Stats & clear
	st := proxy.Stats()
	if st.TileCount != 1 || st.TotalSize == 0 {
		t.Fatalf("unexpected cache stats: %+v", st)
	}
	if err := proxy.ClearCache(); err != nil {
		t.Fatalf("ClearCache failed: %v", err)
	}
	if proxy.Stats().TileCount != 0 {
		t.Fatalf("expected 0 cached tiles after clear")
	}

	// 4. Out-of-bounds coordinates rejected cleanly
	reqBad := httptest.NewRequest(http.MethodGet, "/api/tiles/osm/2/99/1.png", nil)
	recBad := httptest.NewRecorder()
	proxy.ServeTile(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-bounds tile, got %d", recBad.Code)
	}
}
