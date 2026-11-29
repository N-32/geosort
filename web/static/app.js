(() => {
  "use strict";

  // ===== Application State =====
  const state = {
    os: "windows",
    settings: {
      lastSourceDir: "",
      destBaseDir: "",
      defaultAction: "copy",
      conflictMode: "rename",
      recursive: true,
      mapLayer: "osm",
      customTileUrl: "",
      chunkCount: 25,
      recentSources: [],
      recentTargets: [],
    },
    quickFolders: [],
    history: [],
    mapProviders: [],
    tileCache: { tileCount: 0, totalBytes: 0, cacheDir: "" },
    activeMapLayer: "osm",
    tileErrorCount: 0,
    scan: null,
    items: [],
    itemsById: new Map(),

    // Filters
    kindFilter: "all", // "all", "photo", "video"
    unsortedOnly: false,
    minUnix: 0,
    maxUnix: 0,
    dateStartUnix: 0,
    dateEndUnix: 0,
    activeYear: "all",

    // Workspace state
    mode: "manual", // "manual" | "autogroup"
    sideTab: "selected", // "selected" | "inview" | "nogps" | "cloud"
    tool: "pan", // "pan" | "box" | "lasso"
    selectedIds: new Set(),
    lastClickedId: null,
    displayedIds: [],

    // Cloud-only chunk downloader state
    cloudCheckedIds: new Set(),
    cloudDownloading: false,
    cloudDownloadAbort: false,
    cloudFilterText: "",

    // Auto-Group state
    groups: [],
    checkedGroupIds: new Set(),
    highlightedGroupId: null,
    geocodingAbort: false,
    geocodingRunning: false,

    // Lightbox state
    lightboxIds: [],
    lightboxIndex: -1,

    // Folder browser callback
    folderBrowserCallback: null,
    folderBrowserDir: "",
  };

  // ===== Leaflet Map References =====
  let map = null;
  let tileLayers = {};
  let activeTileLayer = null;
  let clusterGroup = null;
  let markersById = new Map();
  let drawState = null; // Active box/lasso gesture

  // ===== DOM Helpers =====
  const $ = (id) => document.getElementById(id);
  const qsa = (sel) => Array.from(document.querySelectorAll(sel));

  // ===== API Helper =====
  async function api(url, opts = {}) {
    const fetchOpts = { ...opts };
    if (opts.body && typeof opts.body === "object") {
      fetchOpts.headers = { "Content-Type": "application/json", ...(opts.headers || {}) };
      fetchOpts.body = JSON.stringify(opts.body);
    }
    const resp = await fetch(url, fetchOpts);
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `Request failed (${resp.status})`);
    }
    return data;
  }

  // ===== Initialization =====
  async function init() {
    initMap();
    bindUIEvents();
    connectHeartbeat();

    try {
      const data = await api("/api/state");
      state.os = data.os || "windows";
      state.settings = { ...state.settings, ...(data.settings || {}) };
      state.quickFolders = data.quickFolders || [];
      state.history = data.history || [];
      state.mapProviders = data.mapProviders || [];
      state.tileCache = data.tileCache || state.tileCache;
      if (data.version && data.version.version) {
        const vLabel = `v${data.version.version}`;
        const vEl = $("app-version");
        vEl.textContent = vLabel;
        vEl.title = data.version.buildDate && data.version.buildDate !== "dev"
          ? `GeoSort ${data.version.label} · Built ${data.version.buildDate}`
          : `GeoSort ${data.version.label}`;
        document.title = `GeoSort ${vLabel} — Photo Map & Folder Organizer`;
      }

      rebuildTileLayers();
      switchMapLayer(state.settings.mapLayer || "osm", false);
      applySettingsToUI();
      renderWelcomeChips();
      updateHistoryBadge();

      if (data.scan && data.scan.items) {
        applyScanResult(data.scan);
      } else if (data.initialDir) {
        await scanFolder(data.initialDir);
      }
    } catch (err) {
      showToast(`Failed to initialize: ${err.message}`, "error");
    }
  }

  function connectHeartbeat() {
    try {
      const es = new EventSource("/api/events");
      es.onerror = () => {
        // Silent reconnect if server is still alive
      };
    } catch (_) {
      // Ignore
    }
  }

  // ===== Map Setup =====
  function initMap() {
    map = L.map("map", {
      center: [28, 5],
      zoom: 2,
      minZoom: 2,
      maxZoom: 19,
      zoomControl: true,
      preferCanvas: true,
    });

    // Default free OpenStreetMap layer immediately via local tile proxy (zero API keys)
    state.mapProviders = [
      { id: "osm", shortLabel: "OSM", name: "OpenStreetMap Standard", attribution: "&copy; OpenStreetMap contributors (ODbL)", maxZoom: 19 },
      { id: "esri-street", shortLabel: "Street", name: "Esri World Street Map", attribution: "Tiles &copy; Esri", maxZoom: 19 },
      { id: "esri-topo", shortLabel: "Topo", name: "Esri World Topographic", attribution: "Tiles &copy; Esri", maxZoom: 19 },
      { id: "esri-satellite", shortLabel: "Satellite", name: "Esri World Imagery", attribution: "Tiles &copy; Esri", maxZoom: 19 },
      { id: "opentopo", shortLabel: "Terrain", name: "OpenTopoMap", attribution: "&copy; OpenStreetMap, OpenTopoMap", maxZoom: 17 },
    ];
    rebuildTileLayers();
    switchMapLayer("osm", false);

    clusterGroup = L.markerClusterGroup({
      maxClusterRadius: 56,
      spiderfyOnMaxZoom: true,
      showCoverageOnHover: false,
      zoomToBoundsOnClick: false,
      iconCreateFunction: createClusterIcon,
    });

    clusterGroup.on("clusterclick", (ev) => {
      if (state.tool !== "pan") return;
      const childMarkers = ev.layer.getAllChildMarkers();
      const childIds = childMarkers.map((m) => m.options.itemId);
      const origEvent = ev.originalEvent;

      if (origEvent && (origEvent.shiftKey || origEvent.ctrlKey || origEvent.metaKey)) {
        // Select all photos in this cluster!
        childIds.forEach((id) => state.selectedIds.add(id));
        onSelectionChanged(true);
        showToast(`Selected ${childIds.length} items from cluster`, "info");
        return;
      }

      // If all photos are very close or at max zoom, spiderfy & select; otherwise zoom in
      const bounds = ev.layer.getBounds();
      if (map.getZoom() >= 17 || (bounds.getNorth() - bounds.getSouth() < 0.0002 && bounds.getEast() - bounds.getWest() < 0.0002)) {
        ev.layer.spiderfy();
      } else {
        map.fitBounds(bounds.pad(0.25), { maxZoom: 17, animate: true });
      }
    });

    map.addLayer(clusterGroup);

    map.on("moveend zoomend", () => {
      updateTabCounts();
      if (state.sideTab === "inview" && state.mode === "manual") {
        renderPhotoGrid();
      }
    });

    bindMapDrawEvents();
  }

  function rebuildTileLayers() {
    tileLayers = {};
    for (const prov of state.mapProviders) {
      const layer = L.tileLayer(`/api/tiles/${encodeURIComponent(prov.id)}/{z}/{x}/{y}.png`, {
        attribution: prov.attribution || prov.name,
        maxZoom: prov.maxZoom || 19,
      });
      layer.on("tileload", () => {
        if (state.tileErrorCount > 0) {
          state.tileErrorCount = 0;
          $("tile-error-banner").classList.add("hidden");
        }
      });
      layer.on("tileerror", () => {
        state.tileErrorCount++;
        if (state.tileErrorCount >= 4) {
          const active = state.mapProviders.find((p) => p.id === state.activeMapLayer);
          $("tile-error-text").textContent = `${active ? active.name : "Map"} tiles failed to load. Check internet access or switch map provider.`;
          $("tile-error-banner").classList.remove("hidden");
        }
      });
      tileLayers[prov.id] = layer;
    }
  }

  function switchMapLayer(layerId, persist = true) {
    if (!tileLayers[layerId]) {
      layerId = tileLayers.osm ? "osm" : Object.keys(tileLayers)[0];
    }
    if (!layerId || !tileLayers[layerId]) return;
    if (activeTileLayer) {
      map.removeLayer(activeTileLayer);
    }
    activeTileLayer = tileLayers[layerId];
    activeTileLayer.addTo(map);
    state.activeMapLayer = layerId;
    state.tileErrorCount = 0;
    $("tile-error-banner").classList.add("hidden");

    qsa(".layer-btn").forEach((b) => {
      b.classList.toggle("active", b.dataset.layer === layerId);
    });

    if (persist) {
      state.settings.mapLayer = layerId;
      api("/api/settings", { method: "POST", body: { mapLayer: layerId } }).catch(() => {});
    }
  }

  async function openMapInfoModal() {
    try {
      const info = await api("/api/map-info");
      state.mapProviders = info.providers || state.mapProviders;
      state.tileCache = info.tileCache || state.tileCache;
      $("custom-tile-url-input").value = info.customTileUrl || "";
    } catch (_) {}
    renderMapInfoModal();
    $("map-info-modal").classList.remove("hidden");
  }

  function renderMapInfoModal() {
    const list = $("map-provider-list");
    list.innerHTML = "";
    for (const prov of state.mapProviders) {
      const isActive = prov.id === state.activeMapLayer;
      const card = document.createElement("div");
      card.className = `provider-card${isActive ? " active" : ""}`;
      card.innerHTML = `
        <div style="min-width:0;flex:1;">
          <div class="provider-title">
            <span>${escapeHtml(prov.name)}</span>
            <span class="provider-free-tag">${escapeHtml(prov.apiKeyInfo || "Free")}</span>
          </div>
          <div class="provider-desc">${escapeHtml(prov.description || "")}</div>
          <div class="provider-url">${escapeHtml(prov.sourceUrl || "")}</div>
        </div>
        <button type="button" class="btn ${isActive ? "btn-primary" : "btn-surface"} btn-sm">
          ${isActive ? "Active" : "Use"}
        </button>
      `;
      card.addEventListener("click", () => {
        rebuildTileLayers();
        switchMapLayer(prov.id, true);
        renderMapInfoModal();
      });
      list.appendChild(card);
    }
    const tc = state.tileCache || { tileCount: 0, totalBytes: 0 };
    $("map-cache-summary").textContent = `${tc.tileCount} tile${tc.tileCount === 1 ? "" : "s"} cached locally (${formatBytes(tc.totalBytes)})`;
  }

  function createClusterIcon(cluster) {
    const markers = cluster.getAllChildMarkers();
    const count = markers.length;
    let coverId = markers[0]?.options?.itemId || "";
    let anySelected = false;
    for (const m of markers) {
      if (state.selectedIds.has(m.options.itemId)) {
        anySelected = true;
        coverId = m.options.itemId;
        break;
      }
    }
    const cls = anySelected ? "cluster-pin has-selected" : "cluster-pin";
    const imgHtml = coverId
      ? `<img src="/api/thumb?id=${encodeURIComponent(coverId)}&size=120" alt="" onerror="this.style.display='none'">`
      : "";
    return L.divIcon({
      className: "photo-pin-wrapper",
      html: `<div class="${cls}" title="Click to zoom · Shift+Click to select all ${count} items">${imgHtml}<span class="cluster-badge">${count}</span></div>`,
      iconSize: [52, 52],
      iconAnchor: [26, 26],
    });
  }

  function createPhotoIcon(item) {
    const isSelected = state.selectedIds.has(item.id);
    const isSorted = Boolean(item.sortedTo);
    const classes = ["photo-pin"];
    if (isSelected) classes.push("selected");
    if (isSorted) classes.push("sorted");

    const extLabel = (item.ext || "").replace(".", "").toUpperCase() || "IMG";
    const videoDot = item.kind === "video" ? `<span class="pin-video-dot">▶</span>` : "";

    return L.divIcon({
      className: "photo-pin-wrapper",
      html: `<div class="${classes.join(" ")}" data-pin-id="${item.id}">
        <img src="/api/thumb?id=${encodeURIComponent(item.id)}&size=110" alt="" loading="lazy"
          onerror="this.outerHTML='<div class=\\'pin-fallback\\'>${escapeHtml(extLabel)}</div>'">
        ${videoDot}
      </div>`,
      iconSize: [46, 52],
      iconAnchor: [23, 49],
    });
  }

  // ===== Box & Lasso Selection on Map =====
  function setMapTool(tool) {
    state.tool = tool;
    qsa(".tool-btn[data-tool]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.tool === tool);
    });
    const mapEl = $("map");
    const isDraw = tool === "box" || tool === "lasso";
    mapEl.classList.toggle("crosshair-mode", isDraw);
    $("draw-hint").classList.toggle("hidden", !isDraw);
    if (isDraw) {
      map.dragging.disable();
    } else {
      map.dragging.enable();
      clearDrawShape();
    }
  }

  function clearDrawShape() {
    if (drawState && drawState.layer) {
      map.removeLayer(drawState.layer);
    }
    drawState = null;
  }

  function bindMapDrawEvents() {
    const container = map.getContainer();

    map.on("mousedown", (e) => {
      if (state.tool !== "box" && state.tool !== "lasso") return;
      if (e.originalEvent.button !== 0) return;

      clearDrawShape();
      const additive = e.originalEvent.shiftKey || e.originalEvent.ctrlKey || e.originalEvent.metaKey;

      if (state.tool === "box") {
        const startLatLng = e.latlng;
        const rect = L.rectangle([startLatLng, startLatLng], {
          color: "#C85A32",
          weight: 2,
          dashArray: "6 4",
          fillColor: "#C85A32",
          fillOpacity: 0.14,
          interactive: false,
        }).addTo(map);
        drawState = { kind: "box", start: startLatLng, end: startLatLng, layer: rect, additive };
      } else if (state.tool === "lasso") {
        const pts = [e.latlng];
        const poly = L.polygon(pts, {
          color: "#C85A32",
          weight: 2,
          dashArray: "6 4",
          fillColor: "#C85A32",
          fillOpacity: 0.14,
          interactive: false,
        }).addTo(map);
        drawState = { kind: "lasso", points: pts, layer: poly, additive };
      }
    });

    map.on("mousemove", (e) => {
      if (!drawState) return;
      if (drawState.kind === "box") {
        drawState.end = e.latlng;
        drawState.layer.setBounds(L.latLngBounds(drawState.start, drawState.end));
      } else if (drawState.kind === "lasso") {
        drawState.points.push(e.latlng);
        drawState.layer.setLatLngs(drawState.points);
      }
    });

    const finishDraw = () => {
      if (!drawState) return;
      const ds = drawState;
      const filteredGPS = getFilteredItems().filter((it) => it.hasGps);
      const matched = [];

      if (ds.kind === "box") {
        const bounds = L.latLngBounds(ds.start, ds.end);
        for (const it of filteredGPS) {
          if (bounds.contains([it.lat, it.lon])) {
            matched.push(it.id);
          }
        }
      } else if (ds.kind === "lasso" && ds.points.length >= 3) {
        const polyXY = ds.points.map((p) => [p.lat, p.lng]);
        for (const it of filteredGPS) {
          if (pointInPolygon([it.lat, it.lon], polyXY)) {
            matched.push(it.id);
          }
        }
      }

      clearDrawShape();
      if (!ds.additive) {
        state.selectedIds.clear();
      }
      matched.forEach((id) => state.selectedIds.add(id));
      setMapTool("pan");
      onSelectionChanged(true);
      showToast(
        matched.length > 0
          ? `Selected ${matched.length} item${matched.length === 1 ? "" : "s"} on map`
          : "No photos inside that area",
        "info"
      );
    };

    map.on("mouseup", finishDraw);
    container.addEventListener("mouseleave", () => {
      if (drawState) finishDraw();
    });
  }

  function pointInPolygon(pt, polygon) {
    const [x, y] = pt;
    let inside = false;
    for (let i = 0, j = polygon.length - 1; i < polygon.length; j = i++) {
      const [xi, yi] = polygon[i];
      const [xj, yj] = polygon[j];
      const intersect = yi > y !== yj > y && x < ((xj - xi) * (y - yi)) / (yj - yi + 1e-12) + xi;
      if (intersect) inside = !inside;
    }
    return inside;
  }

  // ===== Scanning & Data Loading =====
  async function scanFolder(dir) {
    if (!dir) return;
    const recursive = $("chk-recursive").checked;
    $("scan-overlay").classList.remove("hidden");
    $("scan-sub").textContent = dir;

    try {
      const data = await api("/api/scan", {
        method: "POST",
        body: { dir, recursive },
      });
      if (data.settings) {
        state.settings = { ...state.settings, ...data.settings };
        applySettingsToUI();
        renderWelcomeChips();
      }
      applyScanResult(data.scan);
      const cloudNote = data.scan.cloudOnly > 0 ? `, ${data.scan.cloudOnly} cloud-only (not downloaded)` : "";
      showToast(
        `Found ${data.scan.cached} cached (${data.scan.withGps} on map)${cloudNote} in ${(data.scan.durationMs / 1000).toFixed(1)}s`,
        "success"
      );
    } catch (err) {
      showToast(`Scan failed: ${err.message}`, "error");
    } finally {
      $("scan-overlay").classList.add("hidden");
    }
  }

  function updateScanStatsHeader() {
    if (!state.scan) return;
    let cached = 0, cloudOnly = 0, withGps = 0;
    let cloudBytes = 0;
    for (const it of state.items) {
      if (it.cloudOnly) {
        cloudOnly++;
        cloudBytes += it.size || 0;
      } else {
        cached++;
        if (it.hasGps) withGps++;
      }
    }
    $("stat-summary").textContent =
      cloudOnly > 0
        ? `${cached} cached (${withGps} on map)`
        : `${cached} items · ${withGps} on map`;

    const cloudPill = $("btn-cloud-pill");
    if (cloudOnly > 0) {
      $("cloud-pill-label").textContent = `${cloudOnly} in cloud (${formatBytes(cloudBytes)})`;
      cloudPill.classList.remove("hidden");
    } else {
      cloudPill.classList.add("hidden");
    }

    const cloudBadge = $("tab-count-cloud");
    cloudBadge.textContent = String(cloudOnly);
    cloudBadge.classList.toggle("cloud-has-items", cloudOnly > 0);
  }

  function applyScanResult(scan) {
    state.scan = scan;
    state.items = scan.items || [];
    state.itemsById = new Map(state.items.map((it) => [it.id, it]));
    state.selectedIds.clear();
    state.cloudCheckedIds.clear();
    state.lastClickedId = null;

    $("welcome-overlay").classList.add("hidden");
    $("map-toolbar").classList.remove("hidden");
    $("map-layer-bar").classList.remove("hidden");
    $("btn-fit-all").classList.remove("hidden");
    $("scan-stats").classList.remove("hidden");
    $("btn-rescan").disabled = false;
    $("source-path-label").textContent = scan.rootDir;
    $("source-path-label").title = scan.rootDir;
    updateScanStatsHeader();

    // Suggest a sensible default destination folder next to source if user hasn't set one yet
    if (!state.settings.destBaseDir && scan.rootDir) {
      const sep = scan.rootDir.includes("\\") ? "\\" : "/";
      const cleanRoot = scan.rootDir.replace(/[\\/]+$/, "");
      const suggestedDest = `${cleanRoot}${sep}Sorted`;
      $("dest-base-input").value = suggestedDest;
      $("ag-dest-base-input").value = suggestedDest;
    }

    initTimelineRange();
    refreshMapMarkers(true);

    // Choose the most helpful initial tab
    if (scan.cached === 0 && scan.cloudOnly > 0) {
      switchSideTab("cloud");
    } else if (scan.withGps === 0 && scan.withoutGps > 0) {
      switchSideTab("nogps");
    } else {
      switchSideTab("inview");
    }
    updateDockUI();

    if (state.mode === "autogroup") {
      runAutoGroup();
    }
  }

  // ===== Filtering & Timeline =====
  function initTimelineRange() {
    const cachedItems = state.items.filter((it) => !it.cloudOnly);
    const mapPane = document.querySelector(".map-pane");
    if (cachedItems.length === 0) {
      $("timeline-dock").classList.add("hidden");
      if (mapPane) mapPane.classList.remove("has-timeline");
      return;
    }
    let minU = Infinity;
    let maxU = -Infinity;
    const years = new Set();
    for (const it of cachedItems) {
      const u = it.takenUnix || Math.floor(Date.parse(it.takenAt) / 1000);
      if (!Number.isFinite(u) || u <= 0) continue;
      if (u < minU) minU = u;
      if (u > maxU) maxU = u;
      years.add(new Date(u * 1000).getFullYear());
    }
    if (!Number.isFinite(minU)) {
      $("timeline-dock").classList.add("hidden");
      if (mapPane) mapPane.classList.remove("has-timeline");
      return;
    }
    // Expand by 1 hour if all photos are from the same exact second
    if (maxU - minU < 3600) {
      minU -= 3600;
      maxU += 3600;
    }
    state.minUnix = minU;
    state.maxUnix = maxU;
    state.dateStartUnix = minU;
    state.dateEndUnix = maxU;
    state.activeYear = "all";

    $("timeline-dock").classList.remove("hidden");
    if (mapPane) mapPane.classList.add("has-timeline");
    renderYearChips(Array.from(years).sort((a, b) => a - b));
    syncDateControls();
    renderTimelineBars();
  }

  function renderYearChips(years) {
    const wrap = $("timeline-years");
    wrap.innerHTML = "";
    const allBtn = document.createElement("button");
    allBtn.type = "button";
    allBtn.className = "year-chip active";
    allBtn.dataset.year = "all";
    allBtn.textContent = "All Dates";
    wrap.appendChild(allBtn);

    years.forEach((yr) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "year-chip";
      btn.dataset.year = String(yr);
      btn.textContent = String(yr);
      wrap.appendChild(btn);
    });
  }

  function renderTimelineBars() {
    const barsEl = $("timeline-bars");
    barsEl.innerHTML = "";
    const buckets = 48;
    const counts = new Array(buckets).fill(0);
    const span = Math.max(1, state.maxUnix - state.minUnix);

    for (const it of state.items) {
      if (it.cloudOnly) continue;
      if (state.kindFilter !== "all" && it.kind !== state.kindFilter) continue;
      if (state.unsortedOnly && it.sortedTo) continue;
      const idx = Math.min(buckets - 1, Math.max(0, Math.floor(((it.takenUnix - state.minUnix) / span) * buckets)));
      counts[idx]++;
    }
    const maxCount = Math.max(1, ...counts);

    for (let i = 0; i < buckets; i++) {
      const bStart = state.minUnix + (i / buckets) * span;
      const bEnd = state.minUnix + ((i + 1) / buckets) * span;
      const inRange = bEnd >= state.dateStartUnix && bStart <= state.dateEndUnix;
      const bar = document.createElement("div");
      bar.className = `tbar${inRange ? " in-range" : ""}`;
      const pct = counts[i] === 0 ? 6 : Math.max(14, Math.round((counts[i] / maxCount) * 100));
      bar.style.height = `${pct}%`;
      barsEl.appendChild(bar);
    }
  }

  function syncDateControls() {
    const span = Math.max(1, state.maxUnix - state.minUnix);
    const pStart = Math.round(((state.dateStartUnix - state.minUnix) / span) * 100);
    const pEnd = Math.round(((state.dateEndUnix - state.minUnix) / span) * 100);
    $("range-start").value = String(Math.max(0, Math.min(100, pStart)));
    $("range-end").value = String(Math.max(0, Math.min(100, pEnd)));
    $("filter-date-start").value = unixToDateInput(state.dateStartUnix);
    $("filter-date-end").value = unixToDateInput(state.dateEndUnix);

    const isFiltered = state.dateStartUnix > state.minUnix + 60 || state.dateEndUnix < state.maxUnix - 60;
    $("btn-reset-dates").classList.toggle("hidden", !isFiltered);

    qsa(".year-chip").forEach((el) => {
      el.classList.toggle("active", el.dataset.year === String(state.activeYear));
    });
  }

  // Returns locally cached items matching active media/date filters (never cloud-only placeholders).
  function getFilteredItems() {
    return state.items.filter((it) => {
      if (it.cloudOnly) return false;
      if (state.kindFilter !== "all" && it.kind !== state.kindFilter) return false;
      if (state.unsortedOnly && it.sortedTo) return false;
      if (state.dateStartUnix > 0 && it.takenUnix < state.dateStartUnix) return false;
      if (state.dateEndUnix > 0 && it.takenUnix > state.dateEndUnix) return false;
      return true;
    });
  }

  function onFiltersChanged(fitMap = false) {
    renderTimelineBars();
    refreshMapMarkers(fitMap);
    updateTabCounts();
    if (state.sideTab === "cloud") {
      renderCloudPanel();
    } else {
      renderPhotoGrid();
    }
    updateDockUI();
    if (state.mode === "autogroup") {
      runAutoGroup();
    }
  }

  // ===== Map Rendering =====
  function refreshMapMarkers(fitBounds = false) {
    clusterGroup.clearLayers();
    markersById.clear();

    const filtered = getFilteredItems();
    const markers = [];
    const latLngs = [];

    for (const item of filtered) {
      if (!item.hasGps) continue;
      const m = L.marker([item.lat, item.lon], {
        icon: createPhotoIcon(item),
        itemId: item.id,
      });

      m.on("click", (ev) => {
        if (state.tool !== "pan") return;
        const oe = ev.originalEvent;
        const multi = oe && (oe.ctrlKey || oe.metaKey || oe.shiftKey);
        if (multi) {
          if (state.selectedIds.has(item.id)) {
            state.selectedIds.delete(item.id);
          } else {
            state.selectedIds.add(item.id);
          }
        } else {
          if (state.selectedIds.size === 1 && state.selectedIds.has(item.id)) {
            state.selectedIds.clear();
          } else {
            state.selectedIds.clear();
            state.selectedIds.add(item.id);
          }
        }
        onSelectionChanged(true);
      });

      m.on("dblclick", () => {
        openLightboxForItem(item.id);
      });

      markers.push(m);
      markersById.set(item.id, m);
      latLngs.push([item.lat, item.lon]);
    }

    clusterGroup.addLayers(markers);

    if (fitBounds && latLngs.length > 0) {
      const b = L.latLngBounds(latLngs);
      map.fitBounds(b.pad(0.14), { maxZoom: 15, animate: true });
    }
    updateTabCounts();
  }

  function refreshMarkerStyles() {
    for (const [id, marker] of markersById.entries()) {
      const item = state.itemsById.get(id);
      if (item) {
        marker.setIcon(createPhotoIcon(item));
      }
    }
    clusterGroup.refreshClusters();
  }

  // ===== Side Panel & Photo Grid =====
  function switchSideTab(tab) {
    state.sideTab = tab;
    qsa(".panel-tab").forEach((el) => {
      el.classList.toggle("active", el.dataset.tab === tab);
    });
    const isCloud = tab === "cloud";
    $("manual-subbar").classList.toggle("hidden", isCloud);
    $("photo-grid-wrap").classList.toggle("hidden", isCloud);
    $("cloud-panel-view").classList.toggle("hidden", !isCloud);

    if (isCloud) {
      renderCloudPanel();
    } else {
      renderPhotoGrid();
    }
  }

  function getTabItems(tab) {
    const filtered = getFilteredItems();
    if (tab === "selected") {
      return filtered.filter((it) => state.selectedIds.has(it.id));
    }
    if (tab === "nogps") {
      return filtered.filter((it) => !it.hasGps);
    }
    // "inview"
    const bounds = map ? map.getBounds() : null;
    return filtered.filter((it) => it.hasGps && bounds && bounds.contains([it.lat, it.lon]));
  }

  function updateTabCounts() {
    const filtered = getFilteredItems();
    const bounds = map ? map.getBounds() : null;
    let sel = 0, inView = 0, noGps = 0;

    for (const it of filtered) {
      if (state.selectedIds.has(it.id)) sel++;
      if (!it.hasGps) {
        noGps++;
      } else if (bounds && bounds.contains([it.lat, it.lon])) {
        inView++;
      }
    }
    $("tab-count-selected").textContent = String(sel);
    $("tab-count-inview").textContent = String(inView);
    $("tab-count-nogps").textContent = String(noGps);
    updateScanStatsHeader();

    // Compute nearby-time No-GPS helper (within +/- 2 hours of selected items)
    const nearbyIds = findNearbyNoGPSIds(filtered, 2 * 3600);
    const nearbyBtn = $("btn-add-nearby-nogps");
    if (nearbyIds.length > 0 && state.selectedIds.size > 0) {
      nearbyBtn.textContent = `+${nearbyIds.length} nearby No-GPS`;
      nearbyBtn.dataset.ids = JSON.stringify(nearbyIds);
      nearbyBtn.classList.remove("hidden");
    } else {
      nearbyBtn.classList.add("hidden");
    }
  }

  // ===== Cloud-Only Chunk Downloader =====
  function getCloudItemsSorted() {
    const q = (state.cloudFilterText || "").trim().toLowerCase();
    const list = state.items.filter((it) => {
      if (!it.cloudOnly) return false;
      if (state.kindFilter !== "all" && it.kind !== state.kindFilter) return false;
      if (q && !it.name.toLowerCase().includes(q) && !(it.relPath || "").toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });

    const order = $("cloud-order")?.value || "newest";
    list.sort((a, b) => {
      if (order === "oldest") return a.takenUnix - b.takenUnix;
      if (order === "smallest") return (a.size || 0) - (b.size || 0);
      if (order === "name") return a.relPath.localeCompare(b.relPath);
      return b.takenUnix - a.takenUnix; // newest first
    });
    return list;
  }

  function computeNextCloudChunk(sortedCloud) {
    if (!sortedCloud || sortedCloud.length === 0) return [];
    const mode = $("cloud-chunk-mode")?.value || "count";
    if (mode === "size") {
      const maxBytes = (Number($("cloud-chunk-mb")?.value) || 100) * 1024 * 1024;
      const chunk = [];
      let sum = 0;
      for (const it of sortedCloud) {
        if (chunk.length > 0 && sum + (it.size || 0) > maxBytes) break;
        chunk.push(it);
        sum += it.size || 0;
      }
      return chunk;
    }
    const maxCount = Number($("cloud-chunk-count")?.value) || 25;
    return sortedCloud.slice(0, maxCount);
  }

  function renderCloudPanel() {
    const sorted = getCloudItemsSorted();
    const nextChunk = computeNextCloudChunk(sorted);
    const nextBytes = nextChunk.reduce((s, it) => s + (it.size || 0), 0);

    const dlBtn = $("btn-download-chunk");
    if (sorted.length === 0) {
      dlBtn.textContent = "All Files Are Cached Locally";
      dlBtn.disabled = true;
    } else {
      dlBtn.textContent = `Download Next ${nextChunk.length} File${nextChunk.length === 1 ? "" : "s"} (${formatBytes(nextBytes)})`;
      dlBtn.disabled = state.cloudDownloading;
    }

    // Checked cloud files button
    const checkedItems = sorted.filter((it) => state.cloudCheckedIds.has(it.id));
    const chkBtn = $("btn-download-checked");
    if (checkedItems.length > 0) {
      const chkBytes = checkedItems.reduce((s, it) => s + (it.size || 0), 0);
      chkBtn.textContent = `Download ${checkedItems.length} Checked (${formatBytes(chkBytes)})`;
      chkBtn.disabled = state.cloudDownloading;
      chkBtn.classList.remove("hidden");
    } else {
      chkBtn.classList.add("hidden");
    }

    const listEl = $("cloud-list");
    listEl.innerHTML = "";
    if (sorted.length === 0) {
      listEl.innerHTML = `<div class="empty-panel">
        <div class="empty-title">No cloud-only files remaining</div>
        <p class="empty-copy">All photos in this folder are already cached on your computer and ready to map &amp; sort.</p>
      </div>`;
      return;
    }

    const limit = Math.min(sorted.length, 250);
    const frag = document.createDocumentFragment();
    for (let i = 0; i < limit; i++) {
      const it = sorted[i];
      const checked = state.cloudCheckedIds.has(it.id);
      const row = document.createElement("label");
      row.className = `cloud-row${checked ? " checked" : ""}`;
      row.innerHTML = `
        <input type="checkbox" ${checked ? "checked" : ""}>
        <div class="cloud-row-info">
          <div class="cloud-row-name" title="${escapeHtml(it.relPath)}">☁ ${escapeHtml(it.name)}</div>
          <div class="cloud-row-meta">
            <span class="cloud-row-path">${escapeHtml(it.relPath)}</span>
            <span>${formatBytes(it.size)} · ${escapeHtml(formatShortDate(it.modTime))}</span>
          </div>
        </div>
      `;
      row.querySelector("input").addEventListener("change", (e) => {
        if (e.target.checked) state.cloudCheckedIds.add(it.id);
        else state.cloudCheckedIds.delete(it.id);
        row.classList.toggle("checked", e.target.checked);
        renderCloudPanel();
      });
      frag.appendChild(row);
    }
    listEl.appendChild(frag);

    if (sorted.length > limit) {
      const note = document.createElement("div");
      note.className = "hint-text";
      note.style.textAlign = "center";
      note.style.padding = "8px";
      note.textContent = `Showing first ${limit} of ${sorted.length} cloud-only files`;
      listEl.appendChild(note);
    }
  }

  async function downloadCloudItems(items) {
    if (state.cloudDownloading || !items || items.length === 0) return;

    state.cloudDownloading = true;
    state.cloudDownloadAbort = false;
    $("btn-download-chunk").disabled = true;
    $("btn-download-checked").disabled = true;
    $("cloud-progress").classList.remove("hidden");

    const totalBytes = items.reduce((s, it) => s + (it.size || 0), 0);
    let doneCount = 0;
    let doneBytes = 0;
    let mappedNew = 0;
    let failed = 0;

    for (let i = 0; i < items.length; i++) {
      if (state.cloudDownloadAbort) break;
      const target = items[i];
      $("cloud-progress-status").textContent =
        `Downloading ${i + 1} of ${items.length} · ${target.name} (${formatBytes(doneBytes)} / ${formatBytes(totalBytes)})`;
      $("cloud-progress-bar").style.width = `${Math.round((i / items.length) * 100)}%`;

      try {
        const res = await api("/api/hydrate", {
          method: "POST",
          body: { itemId: target.id },
        });
        if (res.item) {
          const idx = state.items.findIndex((x) => x.id === res.item.id);
          if (idx >= 0) state.items[idx] = res.item;
          state.itemsById.set(res.item.id, res.item);
          state.cloudCheckedIds.delete(res.item.id);
          if (res.item.hasGps) mappedNew++;
        }
        doneCount++;
        doneBytes += target.size || 0;
        $("cloud-progress-bar").style.width = `${Math.round(((i + 1) / items.length) * 100)}%`;

        // Live-update map & counts every few files (or on the last file)
        if (doneCount % 3 === 0 || i === items.length - 1) {
          initTimelineRange();
          refreshMapMarkers(false);
          renderCloudPanel();
        }
      } catch (_) {
        failed++;
      }
    }

    state.cloudDownloading = false;
    $("cloud-progress").classList.add("hidden");
    initTimelineRange();
    refreshMapMarkers(doneCount > 0 && mappedNew > 0);
    renderCloudPanel();
    updateDockUI();

    const summaryMsg = `Downloaded ${doneCount} file${doneCount === 1 ? "" : "s"} (${mappedNew} added to map${failed ? `, ${failed} failed` : ""})`;
    showToast(summaryMsg, failed > 0 && doneCount === 0 ? "error" : "success");
  }

  function findNearbyNoGPSIds(filtered, windowSec) {
    if (state.selectedIds.size === 0) return [];
    const selectedTimes = [];
    for (const it of filtered) {
      if (state.selectedIds.has(it.id) && it.hasGps) {
        selectedTimes.push(it.takenUnix);
      }
    }
    if (selectedTimes.length === 0) return [];

    const out = [];
    for (const it of filtered) {
      if (it.hasGps || state.selectedIds.has(it.id)) continue;
      for (const st of selectedTimes) {
        if (Math.abs(it.takenUnix - st) <= windowSec) {
          out.push(it.id);
          break;
        }
      }
    }
    return out;
  }

  function renderPhotoGrid() {
    const items = getTabItems(state.sideTab);
    state.displayedIds = items.map((it) => it.id);

    const grid = $("photo-grid");
    const empty = $("photo-grid-empty");
    grid.innerHTML = "";

    if (items.length === 0) {
      empty.classList.remove("hidden");
      if (state.sideTab === "nogps") {
        empty.querySelector(".empty-title").textContent = "All photos have GPS coordinates";
        empty.querySelector(".empty-copy").textContent = "Every photo matching your current filter is pinned on the map.";
      } else if (state.sideTab === "inview") {
        empty.querySelector(".empty-title").textContent = "No photos in this map area";
        empty.querySelector(".empty-copy").textContent = "Pan, zoom out, or click Fit All to view your pinned photos.";
      } else {
        empty.querySelector(".empty-title").textContent = "No photos selected yet";
        empty.querySelector(".empty-copy").innerHTML = "Click pins on the map, use <strong>Box</strong> or <strong>Lasso</strong> to select an area, or switch to <strong>In View</strong> / <strong>No GPS</strong>.";
      }
      return;
    }

    empty.classList.add("hidden");
    // Render up to 360 cards immediately, with a "Show more" button if huge
    const limit = Math.min(items.length, 360);
    const frag = document.createDocumentFragment();

    for (let i = 0; i < limit; i++) {
      frag.appendChild(buildPhotoCard(items[i]));
    }
    grid.appendChild(frag);

    if (items.length > limit) {
      const more = document.createElement("button");
      more.type = "button";
      more.className = "btn btn-surface btn-sm";
      more.style.gridColumn = "1 / -1";
      more.textContent = `Show all ${items.length} items (${items.length - limit} more)`;
      more.onclick = () => {
        more.remove();
        const extra = document.createDocumentFragment();
        for (let i = limit; i < items.length; i++) {
          extra.appendChild(buildPhotoCard(items[i]));
        }
        grid.appendChild(extra);
      };
      grid.appendChild(more);
    }
  }

  function buildPhotoCard(item) {
    const isSelected = state.selectedIds.has(item.id);
    const card = document.createElement("div");
    card.className = `photo-card${isSelected ? " selected" : ""}`;
    card.dataset.id = item.id;

    const extLabel = (item.ext || "").replace(".", "").toUpperCase() || "FILE";
    const dateShort = formatShortDate(item.takenAt);
    const videoBadge = item.kind === "video" ? `<span class="card-video-badge">▶ VIDEO</span>` : "";
    const sortedBadge = item.sortedTo
      ? `<span class="card-sorted-badge" title="Sorted to ${escapeHtml(item.sortedTo)}">✓ ${escapeHtml(item.sortedTo)}</span>`
      : "";

    card.innerHTML = `
      <div class="photo-thumb-box">
        <img src="/api/thumb?id=${encodeURIComponent(item.id)}&size=240" alt="${escapeHtml(item.name)}" loading="lazy"
          onerror="this.outerHTML='<div class=\\'thumb-placeholder\\'><span>${item.kind === "video" ? "🎬" : "📷"}</span><span>${escapeHtml(extLabel)}</span></div>'">
        <div class="card-check">✓</div>
        <button class="card-expand" type="button" title="Preview photo">⤢</button>
        ${videoBadge}
        ${sortedBadge}
      </div>
      <div class="card-caption" title="${escapeHtml(item.name)} · ${escapeHtml(dateShort)}">
        <span class="card-name">${escapeHtml(dateShort)}</span>
      </div>
    `;

    card.addEventListener("click", (e) => {
      if (e.target.closest(".card-expand")) {
        e.stopPropagation();
        openLightboxForItem(item.id);
        return;
      }
      if (e.shiftKey && state.lastClickedId) {
        const a = state.displayedIds.indexOf(state.lastClickedId);
        const b = state.displayedIds.indexOf(item.id);
        if (a >= 0 && b >= 0) {
          const [lo, hi] = a < b ? [a, b] : [b, a];
          for (let i = lo; i <= hi; i++) {
            state.selectedIds.add(state.displayedIds[i]);
          }
          onSelectionChanged(false);
          return;
        }
      }
      if (state.selectedIds.has(item.id)) {
        state.selectedIds.delete(item.id);
      } else {
        state.selectedIds.add(item.id);
      }
      state.lastClickedId = item.id;
      onSelectionChanged(false);
    });

    card.addEventListener("dblclick", () => openLightboxForItem(item.id));

    card.addEventListener("mouseenter", () => {
      const pinEl = document.querySelector(`[data-pin-id="${item.id}"]`);
      if (pinEl) pinEl.classList.add("hovered");
    });
    card.addEventListener("mouseleave", () => {
      const pinEl = document.querySelector(`[data-pin-id="${item.id}"]`);
      if (pinEl) pinEl.classList.remove("hovered");
    });

    return card;
  }

  function onSelectionChanged(switchToSelectedTab) {
    if (switchToSelectedTab && state.selectedIds.size > 0 && state.mode === "manual") {
      switchSideTab("selected");
    } else if (state.sideTab !== "cloud") {
      renderPhotoGrid();
    }
    refreshMarkerStyles();
    updateTabCounts();
    updateDockUI();
  }

  // ===== Manual Sort Execution =====
  function updateDockUI() {
    const count = state.selectedIds.size;
    const action = state.settings.defaultAction === "move" ? "move" : "copy";
    const actionLabel = action === "move" ? "Move" : "Copy";

    qsa(".action-opt").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.action === action);
    });

    $("dock-selection-summary").textContent =
      count === 0 ? "Select photos to sort" : `${count} item${count === 1 ? "" : "s"} selected`;

    const submitBtn = $("btn-execute-sort");
    submitBtn.textContent = `${actionLabel} ${count} item${count === 1 ? "" : "s"}`;
    submitBtn.classList.toggle("btn-move", action === "move");
    submitBtn.classList.toggle("btn-primary", action !== "move");
    submitBtn.disabled = count === 0;

    $("btn-suggest-name").disabled = count === 0;

    updateAutoGroupDockUI();
  }

  async function suggestManualFolderName() {
    const selected = Array.from(state.selectedIds)
      .map((id) => state.itemsById.get(id))
      .filter(Boolean);
    if (selected.length === 0) return;

    const btn = $("btn-suggest-name");
    const prevText = btn.textContent;
    btn.disabled = true;
    btn.textContent = "Looking up…";

    try {
      selected.sort((a, b) => a.takenUnix - b.takenUnix);
      const startStr = unixToDateInput(selected[0].takenUnix);
      const endStr = unixToDateInput(selected[selected.length - 1].takenUnix);
      let datePart = startStr;
      if (startStr !== endStr) {
        if (startStr.slice(0, 7) === endStr.slice(0, 7)) {
          datePart = `${startStr}_to_${endStr.slice(8)}`;
        } else {
          datePart = `${startStr}_to_${endStr}`;
        }
      }

      const gpsItems = selected.filter((it) => it.hasGps);
      let placePart = "Photos";
      if (gpsItems.length > 0) {
        const avgLat = gpsItems.reduce((s, it) => s + it.lat, 0) / gpsItems.length;
        const avgLon = gpsItems.reduce((s, it) => s + it.lon, 0) / gpsItems.length;
        try {
          const info = await api("/api/geocode", {
            method: "POST",
            body: { lat: avgLat, lon: avgLon },
          });
          const bestPlace = info.streetAddress || info.shortName;
          if (bestPlace) {
            placePart = sanitizeFolderSegment(bestPlace);
          }
        } catch (_) {
          placePart = `${Math.abs(avgLat).toFixed(4)}${avgLat >= 0 ? "N" : "S"}_${Math.abs(avgLon).toFixed(4)}${avgLon >= 0 ? "E" : "W"}`;
        }
      }

      $("subfolder-input").value = `${datePart}_${placePart}`;
      $("subfolder-input").focus();
      $("subfolder-input").select();
    } finally {
      btn.textContent = prevText;
      btn.disabled = state.selectedIds.size === 0;
    }
  }

  async function executeManualSort() {
    const ids = Array.from(state.selectedIds);
    if (ids.length === 0) return;

    const destRoot = $("dest-base-input").value.trim();
    const subfolder = $("subfolder-input").value.trim();
    if (!destRoot) {
      showToast("Please choose a Destination Base Folder first.", "error");
      $("dest-base-input").focus();
      return;
    }
    if (!subfolder) {
      showToast("Please enter a Target Subfolder Name (or click Suggest).", "error");
      $("subfolder-input").focus();
      return;
    }

    const action = state.settings.defaultAction === "move" ? "move" : "copy";
    const conflictMode = $("conflict-mode").value || "rename";
    const btn = $("btn-execute-sort");
    btn.disabled = true;
    btn.textContent = action === "move" ? "Moving…" : "Copying…";

    try {
      const data = await api("/api/sort", {
        method: "POST",
        body: {
          destRoot,
          action,
          conflictMode,
          description: `${action === "move" ? "Moved" : "Copied"} ${ids.length} item(s) to ${subfolder}`,
          assignments: ids.map((id) => ({ itemId: id, subfolder })),
        },
      });
      applySortBatchResult(data, subfolder);
      state.selectedIds.clear();
      onSelectionChanged(false);
    } catch (err) {
      showToast(`Sort failed: ${err.message}`, "error");
    } finally {
      updateDockUI();
    }
  }

  function applySortBatchResult(data, singleSubfolder) {
    const batch = data.batch;
    state.history = data.history || state.history;
    if (data.settings) {
      state.settings = { ...state.settings, ...data.settings };
      applySettingsToUI();
    }
    updateHistoryBadge();

    for (const tr of batch.transfers || []) {
      const item = state.itemsById.get(tr.itemId);
      if (item) {
        if (singleSubfolder) {
          item.sortedTo = singleSubfolder;
        } else {
          // Derive relative folder from destRoot
          const rel = tr.dst.replace(batch.destRoot, "").replace(/^[\\/]+/, "");
          const parts = rel.split(/[\\/]/);
          parts.pop();
          item.sortedTo = parts.join("/") || "Sorted";
        }
        if (tr.action === "move") {
          item.path = tr.dst;
        }
      }
    }

    const transferred = (batch.transfers || []).length;
    const verb = batch.action === "move" ? "Moved" : "Copied";
    let msg = `${verb} ${transferred} item${transferred === 1 ? "" : "s"}`;
    if (batch.skipped > 0) msg += ` (${batch.skipped} skipped)`;
    if (batch.errors && batch.errors.length > 0) msg += ` · ${batch.errors.length} error(s)`;

    const actions = [];
    if (transferred > 0) {
      actions.push({ label: "Undo", onClick: () => undoBatch(batch.id) });
    }
    actions.push({ label: "Open Folder", onClick: () => revealPath(batch.destRoot) });
    showToast(msg, batch.errors && batch.errors.length > 0 ? "error" : "success", actions);
  }

  // ===== Auto-Group Mode =====
  function switchMode(mode) {
    state.mode = mode;
    qsa(".mode-btn").forEach((b) => b.classList.toggle("active", b.dataset.mode === mode));
    $("manual-panel").classList.toggle("hidden", mode !== "manual");
    $("autogroup-panel").classList.toggle("hidden", mode !== "autogroup");

    if (mode === "autogroup") {
      setMapTool("pan");
      runAutoGroup();
    } else {
      state.highlightedGroupId = null;
      refreshMarkerStyles();
    }
  }

  async function runAutoGroup() {
    if (state.items.length === 0) {
      state.groups = [];
      renderAutoGroupList();
      return;
    }
    const filteredIds = getFilteredItems().map((it) => it.id);
    const distVal = Number($("ag-distance").value);
    const gapVal = Number($("ag-timegap").value);
    const options = {
      maxDistanceKm: Number.isFinite(distVal) && distVal > 0 ? distVal : 25,
      maxTimeGapHrs: Number.isFinite(gapVal) && gapVal !== 0 ? gapVal : 72,
      template: $("ag-template").value || "{Date}_{Place}",
      placeDetail: $("ag-place-detail")?.value || "address",
      noGpsMode: $("ag-nogps").value || "match_time",
      noGpsWindowHrs: 6,
    };

    try {
      const data = await api("/api/cluster", {
        method: "POST",
        body: { itemIds: filteredIds, options },
      });
      state.groups = (data.groups || []).map((g) => ({ ...g, userEditedName: false }));
      state.checkedGroupIds = new Set(state.groups.map((g) => g.id));
      state.highlightedGroupId = null;
      renderAutoGroupList();
      updateAutoGroupDockUI();
    } catch (err) {
      showToast(`Clustering failed: ${err.message}`, "error");
    }
  }

  function renderAutoGroupList() {
    const list = $("ag-list");
    list.innerHTML = "";
    $("ag-count-summary").textContent = `${state.groups.length} folder${state.groups.length === 1 ? "" : "s"}`;

    if (state.groups.length === 0) {
      list.innerHTML = `<div class="empty-panel"><div class="empty-title">No groups to show</div><p class="empty-copy">Scan a folder or adjust your date/media filters above.</p></div>`;
      return;
    }

    const frag = document.createDocumentFragment();
    for (const grp of state.groups) {
      const checked = state.checkedGroupIds.has(grp.id);
      const card = document.createElement("div");
      card.className = `ag-card${checked ? "" : " unchecked"}${state.highlightedGroupId === grp.id ? " highlighted" : ""}`;
      card.dataset.groupId = grp.id;

      const dateText = formatDateRange(grp.startDate, grp.endDate);
      const countText = `${grp.itemIds.length} item${grp.itemIds.length === 1 ? "" : "s"}${grp.videoCount ? ` (${grp.videoCount} video)` : ""}`;
      const placeBadge = grp.hasGps
        ? grp.placeResolved
          ? escapeHtml(grp.placeName)
          : `${grp.centerLat.toFixed(2)}, ${grp.centerLon.toFixed(2)}`
        : "No GPS";

      const thumbsHtml = (grp.previewIds || [])
        .slice(0, 5)
        .map(
          (id) =>
            `<img src="/api/thumb?id=${encodeURIComponent(id)}&size=110" alt="" loading="lazy" onerror="this.outerHTML='<div class=\\'ag-thumb-fallback\\'>IMG</div>'">`
        )
        .join("");
      const moreCount = grp.itemIds.length - Math.min(5, (grp.previewIds || []).length);
      const moreHtml = moreCount > 0 ? `<span class="ag-thumb-more">+${moreCount}</span>` : "";

      card.innerHTML = `
        <div class="ag-card-top">
          <input type="checkbox" class="ag-check" ${checked ? "checked" : ""} aria-label="Include folder">
          <input type="text" class="ag-folder-input" value="${escapeHtml(grp.folderName)}" aria-label="Folder name">
          ${grp.hasGps ? `<button type="button" class="btn btn-surface btn-sm ag-show-map" title="Show this group on map">Map</button>` : ""}
        </div>
        <div class="ag-card-meta">
          <span>${escapeHtml(dateText)} · <strong>${escapeHtml(countText)}</strong></span>
          <span>${placeBadge}</span>
        </div>
        <div class="ag-thumbs">${thumbsHtml}${moreHtml}</div>
      `;

      card.querySelector(".ag-check").addEventListener("change", (e) => {
        if (e.target.checked) {
          state.checkedGroupIds.add(grp.id);
        } else {
          state.checkedGroupIds.delete(grp.id);
        }
        card.classList.toggle("unchecked", !e.target.checked);
        updateAutoGroupDockUI();
      });

      card.querySelector(".ag-folder-input").addEventListener("input", (e) => {
        grp.folderName = e.target.value;
        grp.userEditedName = true;
      });

      const showMapBtn = card.querySelector(".ag-show-map");
      if (showMapBtn) {
        showMapBtn.addEventListener("click", () => focusGroupOnMap(grp));
      }

      frag.appendChild(card);
    }
    list.appendChild(frag);
  }

  function focusGroupOnMap(grp) {
    state.highlightedGroupId = grp.id;
    state.selectedIds = new Set(grp.itemIds);
    refreshMarkerStyles();
    qsa(".ag-card").forEach((el) => el.classList.toggle("highlighted", el.dataset.groupId === grp.id));

    if (grp.hasGps) {
      const bounds = L.latLngBounds(
        [grp.minLat, grp.minLon],
        [grp.maxLat, grp.maxLon]
      );
      map.fitBounds(bounds.pad(0.25), { maxZoom: 15, animate: true });
    }
  }

  function updateAutoGroupDockUI() {
    const checkedGroups = state.groups.filter((g) => state.checkedGroupIds.has(g.id));
    const totalItems = checkedGroups.reduce((s, g) => s + g.itemIds.length, 0);
    const action = state.settings.defaultAction === "move" ? "move" : "copy";
    const verb = action === "move" ? "Move" : "Copy";

    $("ag-dock-summary").textContent = `${checkedGroups.length} folder${checkedGroups.length === 1 ? "" : "s"} · ${totalItems} items`;
    const btn = $("btn-apply-autogroup");
    btn.textContent = `${verb} ${checkedGroups.length} folder${checkedGroups.length === 1 ? "" : "s"}`;
    btn.classList.toggle("btn-move", action === "move");
    btn.classList.toggle("btn-primary", action !== "move");
    btn.disabled = checkedGroups.length === 0;

    // Show Merge button when >= 2 groups are checked
    const mergeBtn = $("btn-merge-groups");
    mergeBtn.classList.toggle("hidden", checkedGroups.length < 2);
  }

  function mergeCheckedGroups() {
    const checked = state.groups.filter((g) => state.checkedGroupIds.has(g.id));
    if (checked.length < 2) return;

    const first = checked[0];
    const mergedIds = [];
    const seen = new Set();
    let photoCount = 0, videoCount = 0;
    let minLat = Infinity, maxLat = -Infinity, minLon = Infinity, maxLon = -Infinity;
    let startDate = first.startDate;
    let endDate = first.endDate;
    let hasGps = false;

    for (const g of checked) {
      if (g.startDate < startDate) startDate = g.startDate;
      if (g.endDate > endDate) endDate = g.endDate;
      photoCount += g.photoCount;
      videoCount += g.videoCount;
      if (g.hasGps) {
        hasGps = true;
        minLat = Math.min(minLat, g.minLat);
        maxLat = Math.max(maxLat, g.maxLat);
        minLon = Math.min(minLon, g.minLon);
        maxLon = Math.max(maxLon, g.maxLon);
      }
      for (const id of g.itemIds) {
        if (!seen.has(id)) {
          seen.add(id);
          mergedIds.push(id);
        }
      }
    }

    const merged = {
      ...first,
      hasGps,
      minLat: hasGps ? minLat : 0,
      maxLat: hasGps ? maxLat : 0,
      minLon: hasGps ? minLon : 0,
      maxLon: hasGps ? maxLon : 0,
      centerLat: hasGps ? (minLat + maxLat) / 2 : 0,
      centerLon: hasGps ? (minLon + maxLon) / 2 : 0,
      startDate,
      endDate,
      itemIds: mergedIds,
      previewIds: mergedIds.slice(0, 6),
      photoCount,
      videoCount,
    };

    const checkedSet = new Set(checked.map((g) => g.id));
    const nextGroups = [];
    let inserted = false;
    for (const g of state.groups) {
      if (checkedSet.has(g.id)) {
        if (!inserted) {
          nextGroups.push(merged);
          inserted = true;
        }
      } else {
        nextGroups.push(g);
      }
    }

    state.groups = nextGroups;
    state.checkedGroupIds = new Set([merged.id]);
    renderAutoGroupList();
    updateAutoGroupDockUI();
    showToast(`Merged ${checked.length} groups into "${merged.folderName}"`, "info");
  }

  async function geocodeAllGroups() {
    if (state.geocodingRunning) return;
    const targets = state.groups.filter((g) => g.hasGps && !g.placeResolved);
    if (targets.length === 0) {
      showToast("All group place names are already resolved!", "info");
      return;
    }

    state.geocodingRunning = true;
    state.geocodingAbort = false;
    $("btn-geocode-all").disabled = true;
    $("geocode-progress").classList.remove("hidden");

    const template = $("ag-template").value || "{Date}_{Place}";
    const placeDetail = $("ag-place-detail")?.value || "address";
    let resolved = 0;

    for (let i = 0; i < targets.length; i++) {
      if (state.geocodingAbort) break;
      const g = targets[i];
      $("geocode-status").textContent = `Looking up address ${i + 1} of ${targets.length}…`;
      $("geocode-bar").style.width = `${Math.round(((i + 1) / targets.length) * 100)}%`;

      try {
        const info = await api("/api/geocode", {
          method: "POST",
          body: { lat: g.centerLat, lon: g.centerLon },
        });
        const label = placeDetail === "city"
          ? (info.shortName || info.streetAddress)
          : (info.streetAddress || info.shortName);
        if (label) {
          g.placeName = label;
          g.placeResolved = true;
          if (!g.userEditedName) {
            g.folderName = formatTemplateClient(template, g.startDate, g.endDate, label);
          }
          resolved++;
          renderAutoGroupList();
        }
      } catch (_) {
        // Continue remaining groups gracefully
      }
    }

    state.geocodingRunning = false;
    $("btn-geocode-all").disabled = false;
    $("geocode-progress").classList.add("hidden");
    showToast(`Resolved ${resolved} of ${targets.length} place names`, resolved > 0 ? "success" : "info");
  }

  async function executeAutoGroupSort() {
    const checkedGroups = state.groups.filter((g) => state.checkedGroupIds.has(g.id));
    if (checkedGroups.length === 0) return;

    const destRoot = $("ag-dest-base-input").value.trim();
    if (!destRoot) {
      showToast("Please choose a Destination Base Folder first.", "error");
      $("ag-dest-base-input").focus();
      return;
    }

    const assignments = [];
    for (const g of checkedGroups) {
      const folder = (g.folderName || "").trim();
      if (!folder) continue;
      for (const id of g.itemIds) {
        assignments.push({ itemId: id, subfolder: folder });
      }
    }
    if (assignments.length === 0) {
      showToast("No valid folder names to apply.", "error");
      return;
    }

    const action = state.settings.defaultAction === "move" ? "move" : "copy";
    const conflictMode = $("conflict-mode").value || "rename";
    const btn = $("btn-apply-autogroup");
    btn.disabled = true;
    btn.textContent = action === "move" ? "Moving…" : "Copying…";

    try {
      const data = await api("/api/sort", {
        method: "POST",
        body: {
          destRoot,
          action,
          conflictMode,
          description: `Auto-group: ${action === "move" ? "Moved" : "Copied"} ${assignments.length} items into ${checkedGroups.length} folders`,
          assignments,
        },
      });
      applySortBatchResult(data, null);
      refreshMarkerStyles();
      renderPhotoGrid();
    } catch (err) {
      showToast(`Auto-group sort failed: ${err.message}`, "error");
    } finally {
      updateAutoGroupDockUI();
    }
  }

  // ===== Undo & History =====
  function updateHistoryBadge() {
    const undoable = state.history.filter((b) => !b.undone).length;
    const badge = $("history-badge");
    badge.textContent = String(undoable);
    badge.classList.toggle("hidden", undoable === 0);
  }

  function openHistoryModal() {
    const list = $("history-list");
    list.innerHTML = "";
    if (state.history.length === 0) {
      list.innerHTML = `<div class="empty-panel"><div class="empty-title">No sort operations yet</div><p class="empty-copy">Every Copy or Move batch appears here so you can review or undo it safely.</p></div>`;
    } else {
      for (const b of state.history) {
        const el = document.createElement("div");
        el.className = `history-item${b.undone ? " undone" : ""}`;
        const when = new Date(b.timestamp).toLocaleString();
        const count = (b.transfers || []).length;
        el.innerHTML = `
          <div>
            <div class="history-desc">${escapeHtml(b.description || b.action)}</div>
            <div class="history-meta">${escapeHtml(when)} · ${count} file(s) · ${escapeHtml(b.destRoot)}</div>
          </div>
          <div class="history-actions">
            <button type="button" class="btn btn-surface btn-sm hist-open">Open</button>
            ${b.undone ? `<span class="hint-text">Undone</span>` : `<button type="button" class="btn btn-surface btn-sm hist-undo">Undo</button>`}
          </div>
        `;
        el.querySelector(".hist-open").onclick = () => revealPath(b.destRoot);
        const undoBtn = el.querySelector(".hist-undo");
        if (undoBtn) {
          undoBtn.onclick = async () => {
            await undoBatch(b.id);
            openHistoryModal();
          };
        }
        list.appendChild(el);
      }
    }
    $("history-modal").classList.remove("hidden");
  }

  async function undoBatch(batchId) {
    try {
      const data = await api("/api/undo", {
        method: "POST",
        body: { batchId },
      });
      state.history = data.history || state.history;
      updateHistoryBadge();

      for (const tr of data.batch.transfers || []) {
        const item = state.itemsById.get(tr.itemId);
        if (item) {
          item.sortedTo = "";
          if (tr.action === "move") {
            item.path = tr.src;
          }
        }
      }
      refreshMarkerStyles();
      renderPhotoGrid();
      showToast(`Undone: restored ${data.reverted} file(s)`, "success");
    } catch (err) {
      showToast(`Undo failed: ${err.message}`, "error");
    }
  }

  // ===== Folder Picker (Native Windows Dialog + Built-in Browser Fallback) =====
  async function pickFolder(title, initialDir, onPicked, forceBuiltIn = false) {
    if (!forceBuiltIn) {
      try {
        const res = await api("/api/pick-folder", {
          method: "POST",
          body: { title, initialDir: initialDir || "" },
        });
        if (res.path) {
          onPicked(res.path);
          return;
        }
        if (res.canceled) {
          return;
        }
      } catch (_) {
        // Fall through to built-in folder browser
      }
    }
    openFolderBrowserModal(title, initialDir, onPicked);
  }

  async function openFolderBrowserModal(title, initialDir, onPicked) {
    state.folderBrowserCallback = onPicked;
    $("folder-modal-title").textContent = title || "Choose Folder";
    $("folder-modal").classList.remove("hidden");
    await loadFolderBrowserDir(initialDir || "");
  }

  async function loadFolderBrowserDir(dir) {
    try {
      const data = await api(`/api/browse?dir=${encodeURIComponent(dir || "")}`);
      state.folderBrowserDir = data.dir;
      $("fb-path-input").value = data.dir;
      $("fb-up").disabled = !data.parent;
      $("fb-up").dataset.parent = data.parent || "";

      const quickEl = $("fb-quick");
      quickEl.innerHTML = "";
      for (const q of data.quickFolders || []) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "fb-item";
        btn.textContent = `${q.kind === "drive" ? "💾" : "📁"} ${q.label}`;
        btn.onclick = () => loadFolderBrowserDir(q.path);
        quickEl.appendChild(btn);
      }

      const dirsEl = $("fb-dirs");
      dirsEl.innerHTML = "";
      if (!data.subDirs || data.subDirs.length === 0) {
        dirsEl.innerHTML = `<div class="hint-text" style="padding:12px;">No subfolders inside this directory.</div>`;
      } else {
        for (const sub of data.subDirs) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "fb-item";
          btn.textContent = `📁 ${sub.name}`;
          btn.onclick = () => loadFolderBrowserDir(sub.path);
          dirsEl.appendChild(btn);
        }
      }
    } catch (err) {
      showToast(`Cannot open folder: ${err.message}`, "error");
    }
  }

  // ===== Lightbox =====
  function openLightboxForItem(itemId) {
    const list = state.displayedIds.includes(itemId)
      ? state.displayedIds
      : getFilteredItems().map((it) => it.id);
    const idx = list.indexOf(itemId);
    if (idx < 0) return;

    state.lightboxIds = list;
    state.lightboxIndex = idx;
    renderLightbox();
    $("lightbox").classList.remove("hidden");
  }

  function renderLightbox() {
    const id = state.lightboxIds[state.lightboxIndex];
    const item = state.itemsById.get(id);
    if (!item) return;

    $("lb-filename").textContent = item.name;
    const isSel = state.selectedIds.has(item.id);
    $("lb-toggle-select").textContent = isSel ? "✓ Selected" : "Select";
    $("lb-toggle-select").classList.toggle("btn-primary", isSel);
    $("lb-toggle-select").classList.toggle("btn-surface", !isSel);
    $("lb-locate-map").classList.toggle("hidden", !item.hasGps);

    const wrap = $("lb-media-wrap");
    wrap.innerHTML = "";

    if (item.kind === "video") {
      const vid = document.createElement("video");
      vid.src = `/api/media?id=${encodeURIComponent(item.id)}`;
      vid.controls = true;
      vid.autoplay = false;
      vid.playsInline = true;
      wrap.appendChild(vid);
    } else if (item.ext === ".heic" || item.ext === ".heif") {
      // Browsers on Windows rarely decode raw HEIC directly; use high-res server-converted thumbnail!
      const img = document.createElement("img");
      img.src = `/api/thumb?id=${encodeURIComponent(item.id)}&size=1100`;
      img.alt = item.name;
      img.onerror = () => {
        wrap.innerHTML = `<div style="color:#fff;text-align:center;padding:24px;">
          <div style="font-size:16px;font-weight:700;margin-bottom:8px;">HEIC Preview Unavailable</div>
          <p style="color:#b8c2cc;margin:0 0 14px;">Install Microsoft's free HEIF Image Extensions or open this photo directly in Windows Photos.</p>
          <button type="button" class="btn btn-primary" onclick="document.getElementById('lb-open-ext').click()">Open in Windows Photos</button>
        </div>`;
      };
      wrap.appendChild(img);
    } else {
      const img = document.createElement("img");
      img.src = `/api/media?id=${encodeURIComponent(item.id)}`;
      img.alt = item.name;
      wrap.appendChild(img);
    }

    const metaRows = [
      ["Taken", new Date(item.takenAt).toLocaleString()],
      ["Date Source", item.dateSource.toUpperCase()],
      ["GPS", item.hasGps ? `${item.lat.toFixed(5)}, ${item.lon.toFixed(5)}` : "None"],
      ["Type", `${item.kind.toUpperCase()} (${item.ext.toUpperCase()})`],
      ["Size", formatBytes(item.size)],
    ];
    if (item.width && item.height) metaRows.push(["Dimensions", `${item.width} × ${item.height}`]);
    if (item.cameraMake || item.cameraModel) metaRows.push(["Camera", [item.cameraMake, item.cameraModel].filter(Boolean).join(" ")]);
    if (item.sortedTo) metaRows.push(["Sorted To", item.sortedTo]);
    metaRows.push(["Path", item.path]);

    $("lb-meta").innerHTML = metaRows
      .map(([k, v]) => `<dt>${escapeHtml(k)}</dt><dd>${escapeHtml(v)}</dd>`)
      .join("");
  }

  function closeLightbox() {
    $("lightbox").classList.add("hidden");
    $("lb-media-wrap").innerHTML = ""; // Stop video playback immediately
  }

  // ===== Settings & Welcome UI Helpers =====
  function applySettingsToUI() {
    $("chk-recursive").checked = state.settings.recursive !== false;
    if (state.settings.destBaseDir) {
      $("dest-base-input").value = state.settings.destBaseDir;
      $("ag-dest-base-input").value = state.settings.destBaseDir;
    }
    $("conflict-mode").value = state.settings.conflictMode || "rename";
    if (state.settings.chunkCount && $("cloud-chunk-count")) {
      const opt = Array.from($("cloud-chunk-count").options).find((o) => Number(o.value) === Number(state.settings.chunkCount));
      if (opt) $("cloud-chunk-count").value = opt.value;
    }
    renderRecentTargetChips();
    updateDockUI();
  }

  function renderWelcomeChips() {
    const recents = state.settings.recentSources || [];
    const recBlock = $("welcome-recent-section");
    const recWrap = $("welcome-recent-chips");
    recWrap.innerHTML = "";
    if (recents.length > 0) {
      recBlock.classList.remove("hidden");
      for (const dir of recents) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "chip-btn";
        b.textContent = dir;
        b.title = dir;
        b.onclick = () => scanFolder(dir);
        recWrap.appendChild(b);
      }
    } else {
      recBlock.classList.add("hidden");
    }

    const qWrap = $("welcome-quick-chips");
    qWrap.innerHTML = "";
    for (const q of state.quickFolders || []) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "chip-btn";
      b.textContent = q.label;
      b.title = q.path;
      b.onclick = () => scanFolder(q.path);
      qWrap.appendChild(b);
    }
  }

  function renderRecentTargetChips() {
    const wrap = $("recent-target-chips");
    wrap.innerHTML = "";
    for (const name of (state.settings.recentTargets || []).slice(0, 6)) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "recent-chip";
      b.textContent = name;
      b.title = `Use "${name}"`;
      b.onclick = () => {
        $("subfolder-input").value = name;
      };
      wrap.appendChild(b);
    }
  }

  async function revealPath(targetPath, itemId = "") {
    try {
      await api("/api/reveal", { method: "POST", body: { path: targetPath, itemId } });
    } catch (err) {
      showToast(`Could not open folder: ${err.message}`, "error");
    }
  }

  async function openExternalFile(itemId) {
    try {
      await api("/api/open", { method: "POST", body: { itemId } });
    } catch (err) {
      showToast(`Could not open file: ${err.message}`, "error");
    }
  }

  // ===== Event Bindings =====
  function bindUIEvents() {
    // Source folder pickers
    $("btn-pick-source").addEventListener("click", () => {
      pickFolder("Choose Photo Folder to Scan", state.scan?.rootDir || state.settings.lastSourceDir, (dir) => {
        scanFolder(dir);
      });
    });

    $("welcome-pick-btn").addEventListener("click", () => {
      pickFolder("Choose Photo Folder to Scan", state.settings.lastSourceDir, (dir) => {
        scanFolder(dir);
      });
    });

    $("welcome-browse-btn").addEventListener("click", () => {
      pickFolder("Choose Photo Folder to Scan", state.settings.lastSourceDir, (dir) => {
        scanFolder(dir);
      }, true);
    });

    $("welcome-path-form").addEventListener("submit", (e) => {
      e.preventDefault();
      const val = $("welcome-path-input").value.trim();
      if (val) scanFolder(val);
    });

    $("btn-rescan").addEventListener("click", () => {
      if (state.scan?.rootDir) scanFolder(state.scan.rootDir);
    });

    $("chk-recursive").addEventListener("change", () => {
      if (state.scan?.rootDir) scanFolder(state.scan.rootDir);
    });

    // Mode switcher
    qsa(".mode-btn").forEach((btn) => {
      btn.addEventListener("click", () => switchMode(btn.dataset.mode));
    });

    // Top-bar cloud pill opens the Cloud tab directly
    $("btn-cloud-pill").addEventListener("click", () => {
      if (state.mode !== "manual") switchMode("manual");
      switchSideTab("cloud");
    });

    // Map tools
    qsa(".tool-btn[data-tool]").forEach((btn) => {
      btn.addEventListener("click", () => setMapTool(btn.dataset.tool));
    });

    $("btn-select-view").addEventListener("click", () => {
      const inView = getTabItems("inview");
      state.selectedIds = new Set(inView.map((it) => it.id));
      onSelectionChanged(true);
      showToast(`Selected ${inView.length} item${inView.length === 1 ? "" : "s"} in map view`, "info");
    });

    $("btn-fit-all").addEventListener("click", () => {
      const filteredGPS = getFilteredItems().filter((it) => it.hasGps);
      if (filteredGPS.length > 0) {
        map.fitBounds(L.latLngBounds(filteredGPS.map((it) => [it.lat, it.lon])).pad(0.14), { maxZoom: 15, animate: true });
      }
    });

    // Kind & Unsorted filters
    qsa(".filter-pill[data-kind]").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.kindFilter = btn.dataset.kind;
        qsa(".filter-pill[data-kind]").forEach((b) => b.classList.toggle("active", b === btn));
        onFiltersChanged(false);
      });
    });

    $("btn-unsorted-only").addEventListener("click", (e) => {
      state.unsortedOnly = !state.unsortedOnly;
      e.currentTarget.classList.toggle("active", state.unsortedOnly);
      onFiltersChanged(false);
    });

    // Base map layers & Map Info modal
    qsa(".layer-btn").forEach((btn) => {
      btn.addEventListener("click", () => switchMapLayer(btn.dataset.layer, true));
    });

    $("btn-map-info").addEventListener("click", openMapInfoModal);
    $("btn-tile-switch").addEventListener("click", openMapInfoModal);

    $("btn-clear-tile-cache").addEventListener("click", async () => {
      try {
        const res = await api("/api/tiles/clear", { method: "POST" });
        state.tileCache = res.tileCache || { tileCount: 0, totalBytes: 0 };
        renderMapInfoModal();
        showToast("Local map tile cache cleared", "info");
      } catch (err) {
        showToast(`Could not clear tile cache: ${err.message}`, "error");
      }
    });

    $("btn-save-custom-tile").addEventListener("click", async () => {
      const url = $("custom-tile-url-input").value.trim();
      try {
        const res = await api("/api/settings", {
          method: "POST",
          body: { customTileUrl: url, mapLayer: url ? "custom" : "osm" },
        });
        if (res.mapProviders) state.mapProviders = res.mapProviders;
        if (res.settings) state.settings = { ...state.settings, ...res.settings };
        rebuildTileLayers();
        switchMapLayer(url ? "custom" : "osm", false);
        renderMapInfoModal();
        showToast(url ? "Switched to custom map tile URL" : "Custom URL cleared; using OpenStreetMap", "success");
      } catch (err) {
        showToast(`Failed to save custom map URL: ${err.message}`, "error");
      }
    });

    // Timeline controls
    $("timeline-years").addEventListener("click", (e) => {
      const btn = e.target.closest(".year-chip");
      if (!btn) return;
      const yr = btn.dataset.year;
      state.activeYear = yr;
      if (yr === "all") {
        state.dateStartUnix = state.minUnix;
        state.dateEndUnix = state.maxUnix;
      } else {
        const yNum = Number(yr);
        state.dateStartUnix = Math.max(state.minUnix, Math.floor(new Date(yNum, 0, 1, 0, 0, 0).getTime() / 1000));
        state.dateEndUnix = Math.min(state.maxUnix, Math.floor(new Date(yNum, 11, 31, 23, 59, 59).getTime() / 1000));
      }
      syncDateControls();
      onFiltersChanged(false);
    });

    const onSliderInput = () => {
      let v1 = Number($("range-start").value);
      let v2 = Number($("range-end").value);
      if (v1 > v2) [v1, v2] = [v2, v1];
      const span = Math.max(1, state.maxUnix - state.minUnix);
      state.dateStartUnix = Math.floor(state.minUnix + (v1 / 100) * span);
      state.dateEndUnix = Math.ceil(state.minUnix + (v2 / 100) * span);
      state.activeYear = "custom";
      syncDateControls();
      onFiltersChanged(false);
    };
    $("range-start").addEventListener("input", onSliderInput);
    $("range-end").addEventListener("input", onSliderInput);

    const onDateInputChange = () => {
      const s = $("filter-date-start").value;
      const e = $("filter-date-end").value;
      if (s) state.dateStartUnix = Math.floor(new Date(s + "T00:00:00").getTime() / 1000);
      if (e) state.dateEndUnix = Math.floor(new Date(e + "T23:59:59").getTime() / 1000);
      state.activeYear = "custom";
      syncDateControls();
      onFiltersChanged(false);
    };
    $("filter-date-start").addEventListener("change", onDateInputChange);
    $("filter-date-end").addEventListener("change", onDateInputChange);

    $("btn-reset-dates").addEventListener("click", () => {
      state.dateStartUnix = state.minUnix;
      state.dateEndUnix = state.maxUnix;
      state.activeYear = "all";
      syncDateControls();
      onFiltersChanged(false);
    });

    // Side panel tabs & selection actions
    qsa(".panel-tab").forEach((btn) => {
      btn.addEventListener("click", () => switchSideTab(btn.dataset.tab));
    });

    $("btn-select-tab").addEventListener("click", () => {
      state.displayedIds.forEach((id) => state.selectedIds.add(id));
      onSelectionChanged(false);
    });

    $("btn-clear-selection").addEventListener("click", () => {
      state.selectedIds.clear();
      onSelectionChanged(false);
    });

    $("btn-add-nearby-nogps").addEventListener("click", (e) => {
      try {
        const ids = JSON.parse(e.currentTarget.dataset.ids || "[]");
        ids.forEach((id) => state.selectedIds.add(id));
        onSelectionChanged(true);
        showToast(`Added ${ids.length} nearby-time No-GPS item(s) to selection`, "info");
      } catch (_) {}
    });

    // Cloud Chunk Downloader controls
    $("cloud-chunk-mode").addEventListener("change", (e) => {
      const bySize = e.target.value === "size";
      $("cloud-count-wrap").classList.toggle("hidden", bySize);
      $("cloud-size-wrap").classList.toggle("hidden", !bySize);
      renderCloudPanel();
    });
    $("cloud-chunk-count").addEventListener("change", (e) => {
      const n = Number(e.target.value) || 25;
      state.settings.chunkCount = n;
      api("/api/settings", { method: "POST", body: { chunkCount: n } }).catch(() => {});
      renderCloudPanel();
    });
    $("cloud-chunk-mb").addEventListener("change", () => renderCloudPanel());
    $("cloud-order").addEventListener("change", () => renderCloudPanel());
    $("cloud-filter-input").addEventListener("input", (e) => {
      state.cloudFilterText = e.target.value;
      renderCloudPanel();
    });
    $("btn-download-chunk").addEventListener("click", () => {
      const nextChunk = computeNextCloudChunk(getCloudItemsSorted());
      downloadCloudItems(nextChunk);
    });
    $("btn-download-checked").addEventListener("click", () => {
      const checked = getCloudItemsSorted().filter((it) => state.cloudCheckedIds.has(it.id));
      downloadCloudItems(checked);
    });
    $("btn-cancel-download").addEventListener("click", () => {
      state.cloudDownloadAbort = true;
    });

    // Action toggles (Copy / Move) synced across both docks
    qsa(".action-opt").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.settings.defaultAction = btn.dataset.action;
        updateDockUI();
        api("/api/settings", { method: "POST", body: { defaultAction: btn.dataset.action } }).catch(() => {});
      });
    });

    $("conflict-mode").addEventListener("change", (e) => {
      state.settings.conflictMode = e.target.value;
      api("/api/settings", { method: "POST", body: { conflictMode: e.target.value } }).catch(() => {});
    });

    // Sync destination inputs between Manual & Auto-Group docks
    const syncDest = (val) => {
      $("dest-base-input").value = val;
      $("ag-dest-base-input").value = val;
      state.settings.destBaseDir = val;
    };
    $("dest-base-input").addEventListener("input", (e) => syncDest(e.target.value));
    $("ag-dest-base-input").addEventListener("input", (e) => syncDest(e.target.value));

    const pickDestHandler = () => {
      pickFolder("Choose Destination Base Folder", $("dest-base-input").value.trim(), (dir) => {
        syncDest(dir);
        api("/api/settings", { method: "POST", body: { destBaseDir: dir } }).catch(() => {});
      });
    };
    $("btn-pick-dest").addEventListener("click", pickDestHandler);
    $("btn-ag-pick-dest").addEventListener("click", pickDestHandler);

    const openDestHandler = () => {
      const p = $("dest-base-input").value.trim();
      if (p) revealPath(p);
    };
    $("btn-open-dest").addEventListener("click", openDestHandler);
    $("btn-ag-open-dest").addEventListener("click", openDestHandler);

    $("btn-suggest-name").addEventListener("click", suggestManualFolderName);
    $("btn-execute-sort").addEventListener("click", executeManualSort);

    // Auto-Group controls
    ["ag-distance", "ag-timegap", "ag-template", "ag-place-detail", "ag-nogps"].forEach((id) => {
      $(id).addEventListener("change", () => runAutoGroup());
    });
    $("btn-geocode-all").addEventListener("click", geocodeAllGroups);
    $("btn-cancel-geocode").addEventListener("click", () => {
      state.geocodingAbort = true;
    });
    $("btn-merge-groups").addEventListener("click", mergeCheckedGroups);
    $("btn-apply-autogroup").addEventListener("click", executeAutoGroupSort);

    // History & Exit
    $("btn-history").addEventListener("click", openHistoryModal);
    $("btn-exit").addEventListener("click", async () => {
      try {
        await api("/api/shutdown", { method: "POST" });
      } catch (_) {}
      window.close();
      document.body.innerHTML = `<div style="display:flex;height:100vh;align-items:center;justify-content:center;font-family:sans-serif;color:#53606c;">GeoSort has closed. You may close this window.</div>`;
    });

    // Built-in folder browser modal events
    $("fb-up").addEventListener("click", (e) => {
      const parent = e.currentTarget.dataset.parent;
      if (parent) loadFolderBrowserDir(parent);
    });
    $("fb-path-form").addEventListener("submit", (e) => {
      e.preventDefault();
      loadFolderBrowserDir($("fb-path-input").value.trim());
    });
    $("fb-select-btn").addEventListener("click", () => {
      const chosen = $("fb-path-input").value.trim() || state.folderBrowserDir;
      $("folder-modal").classList.add("hidden");
      if (chosen && state.folderBrowserCallback) {
        state.folderBrowserCallback(chosen);
      }
    });

    // Lightbox events
    $("lb-prev").addEventListener("click", () => {
      if (state.lightboxIndex > 0) {
        state.lightboxIndex--;
        renderLightbox();
      }
    });
    $("lb-next").addEventListener("click", () => {
      if (state.lightboxIndex < state.lightboxIds.length - 1) {
        state.lightboxIndex++;
        renderLightbox();
      }
    });
    $("lb-toggle-select").addEventListener("click", () => {
      const id = state.lightboxIds[state.lightboxIndex];
      if (!id) return;
      if (state.selectedIds.has(id)) state.selectedIds.delete(id);
      else state.selectedIds.add(id);
      onSelectionChanged(false);
      renderLightbox();
    });
    $("lb-locate-map").addEventListener("click", () => {
      const id = state.lightboxIds[state.lightboxIndex];
      const item = state.itemsById.get(id);
      if (item && item.hasGps) {
        closeLightbox();
        map.setView([item.lat, item.lon], 16, { animate: true });
      }
    });
    $("lb-reveal").addEventListener("click", () => {
      const id = state.lightboxIds[state.lightboxIndex];
      if (id) revealPath("", id);
    });
    $("lb-open-ext").addEventListener("click", () => {
      const id = state.lightboxIds[state.lightboxIndex];
      if (id) openExternalFile(id);
    });

    // Modal close buttons / backdrops
    qsa("[data-close]").forEach((el) => {
      el.addEventListener("click", () => {
        const target = el.dataset.close;
        if (target === "lightbox") closeLightbox();
        else $(target).classList.add("hidden");
      });
    });

    // Keyboard shortcuts
    document.addEventListener("keydown", (e) => {
      if (!$("lightbox").classList.contains("hidden")) {
        if (e.key === "Escape") closeLightbox();
        else if (e.key === "ArrowLeft") $("lb-prev").click();
        else if (e.key === "ArrowRight") $("lb-next").click();
        else if (e.key === " ") {
          e.preventDefault();
          $("lb-toggle-select").click();
        }
        return;
      }
      if (e.key === "Escape") {
        if (state.tool !== "pan") setMapTool("pan");
        $("folder-modal").classList.add("hidden");
        $("history-modal").classList.add("hidden");
        $("map-info-modal").classList.add("hidden");
      }
    });
  }

  // ===== Toast Notifications =====
  function showToast(message, type = "info", actions = []) {
    const container = $("toast-container");
    const toast = document.createElement("div");
    toast.className = `toast toast-${type}`;

    const text = document.createElement("span");
    text.textContent = message;
    toast.appendChild(text);

    for (const act of actions) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "toast-action";
      btn.textContent = act.label;
      btn.onclick = () => {
        act.onClick();
        toast.remove();
      };
      toast.appendChild(btn);
    }

    container.appendChild(toast);
    setTimeout(() => {
      toast.remove();
    }, actions.length > 0 ? 7500 : 4200);
  }

  // ===== Utilities =====
  function unixToDateInput(u) {
    const d = new Date(u * 1000);
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, "0");
    const day = String(d.getDate()).padStart(2, "0");
    return `${y}-${m}-${day}`;
  }

  function formatShortDate(iso) {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    return d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
  }

  function formatDateRange(startIso, endIso) {
    const a = formatShortDate(startIso);
    const b = formatShortDate(endIso);
    return a === b ? a : `${a} – ${b}`;
  }

  function formatTemplateClient(template, startIso, endIso, place) {
    const s = new Date(startIso);
    const e = new Date(endIso);
    const sStr = unixToDateInput(Math.floor(s.getTime() / 1000));
    const eStr = unixToDateInput(Math.floor(e.getTime() / 1000));
    let dateStr = sStr;
    if (sStr !== eStr) {
      dateStr = sStr.slice(0, 7) === eStr.slice(0, 7) ? `${sStr}_to_${eStr.slice(8)}` : `${sStr}_to_${eStr}`;
    }
    const cleanPlace = sanitizeFolderSegment(place);
    return template
      .replaceAll("{Date}", dateStr)
      .replaceAll("{StartDate}", sStr)
      .replaceAll("{Year}", sStr.slice(0, 4))
      .replaceAll("{Month}", sStr.slice(5, 7))
      .replaceAll("{Place}", cleanPlace);
  }

  function sanitizeFolderSegment(s) {
    return (s || "")
      .trim()
      .replace(/,\s*/g, "_")
      .replace(/[\\/:*?"<>|]/g, "-")
      .replace(/\s+/g, "_")
      .replace(/__+/g, "_")
      .replace(/^[._\-\s]+|[._\-\s]+$/g, "") || "Location";
  }

  function formatBytes(bytes) {
    if (!bytes) return "0 B";
    const units = ["B", "KB", "MB", "GB"];
    let i = 0;
    let v = bytes;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
  }

  function escapeHtml(str) {
    return String(str || "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  // Boot
  window.addEventListener("DOMContentLoaded", init);
})();
