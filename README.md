# GeoSort — Windows Photo Map & Folder Organizer

**GeoSort** is a single-file, zero-install Windows application (`geosort.exe`) that plots your photos and videos on an interactive map by where and when they were taken, so you can cleanly sort them into folders before copying them to a shared drive.

## Features

- **Single Standalone `.exe`** — Zero installation, zero external runtime dependencies. Runs 100% locally on your PC.
- **OneDrive & Google Drive Cloud-Safe Mode**
  - Automatically detects online-only (uncached) placeholders via Windows file attributes (`FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS`, `FILE_ATTRIBUTE_RECALL_ON_OPEN`, `FILE_ATTRIBUTE_OFFLINE`) **without opening files or triggering downloads**.
  - Only **locally cached** photos are shown on the map and sorted by default.
  - Open the **Cloud** tab (or click the top-bar **☁ N in cloud** pill) to download more files in controlled chunks — by **number of files** (`10`, `25`, `50`, `100`, `250`), by **max download size** (`50 MB`–`1 GB`), or by selecting specific files — with live progress and a **Stop** button. Each downloaded photo is immediately mapped.
- **Free, Zero-API-Key Maps & Transparent Map Info**
  - Includes 5 built-in free map layers requiring **no API key**: **OpenStreetMap Standard** (default), **Esri World Street Map**, **Esri World Topographic**, **Esri World Imagery (Satellite)**, and **OpenTopoMap**.
  - Tiles are fetched through GeoSort's local tile proxy and cached on disk (`%APPDATA%\GeoSort\tiles`) for fast panning and reduced bandwidth.
  - Click **Map Info** at the top right of the map to inspect the active map provider, source URL, attribution, local cache size (with Clear Cache), or configure a custom XYZ tile URL.
- **Broad Media Support** — Reads GPS coordinates and capture timestamps directly from:
  - Standard photos: **JPEG** (`.jpg`, `.jpeg`), **PNG** (`.png`)
  - iPhone photos: **HEIC / HEIF** (`.heic`, `.heif`)
  - Videos: **MP4, MOV, M4V** (Apple QuickTime ISO 6709 + Android `©xyz` atoms — scans multi-GB videos in milliseconds without reading video payloads)
- **Interactive Map, Manual Sort & Auto-Group**
  - Thumbnail pins & smart clustering, **Click / Shift+Click**, **Box Select**, **Lasso Select**, **In View**, and **Date-range timeline histogram**.
  - **No-GPS tab** plus one-click **"+N nearby No-GPS"** to include screenshots or camera photos taken within ±2 hours of your selected trip.
  - **Suggest from Map & Date** & **Auto-Group Wizard** with optional OpenStreetMap Nominatim place-name lookup, group merging, and live map highlighting.
- **Safe by Default**
  - Defaults to **Copy** (non-destructive) with **Auto-rename** conflict protection (never overwrites files).
  - Safe cross-drive & network-share transfers (`D:\Sorted` or `\\Server\Share\Photos`) with full **Undo** history.

## Quick Start on Windows

1. Copy `dist/geosort.exe` anywhere on your Windows 10/11 PC (e.g., Desktop or `Documents`).
2. Double-click `geosort.exe` (or drag-and-drop a photo folder directly onto `geosort.exe`).
3. GeoSort opens in a clean standalone window. Click **Choose Photo Folder…** (or pick OneDrive / Google Drive from Quick Locations).
4. Sort your cached photos manually from the map or via **Auto-Group**, and use the **Cloud** tab whenever you want to pull down the next chunk of cloud-only photos.

## Building from Source

Requires Go 1.22+ (zero external Go module dependencies):

```bash
# Build Windows x64 executable
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-s -w -H=windowsgui" -o dist/geosort.exe .

# Run test suite
go test -v ./...
```
