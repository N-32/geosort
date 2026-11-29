package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildTestTIFF constructs a valid Little-Endian TIFF/EXIF block with GPS + DateTimeOriginal + optional thumbnail.
func buildTestTIFF(latDeg, latMin, latSec float64, latRef string, lonDeg, lonMin, lonSec float64, lonRef string, dtOrig string, thumb []byte) []byte {
	var buf bytes.Buffer
	bo := binary.LittleEndian

	// TIFF Header (8 bytes)
	buf.WriteString("II")
	_ = binary.Write(&buf, bo, uint16(42))
	_ = binary.Write(&buf, bo, uint32(8)) // IFD0 starts at 8

	// Reserve space for IFD0 (4 entries: Make, Orientation, ExifIFD, GPSIFD)
	// 2 (count) + 4*12 (entries) + 4 (nextIFD) = 54 bytes -> ends at 62
	ifd0Start := 8
	ifd0Size := 2 + 4*12 + 4
	nextPos := ifd0Start + ifd0Size

	// Make string "TestCam\x00" (8 bytes)
	makeOff := nextPos
	makeBytes := []byte("TestCam\x00")
	nextPos += len(makeBytes)

	// ExifIFD (1 entry: DateTimeOriginal) -> 2 + 12 + 4 = 18 bytes
	exifIFDOff := nextPos
	nextPos += 18
	dtBytes := append([]byte(dtOrig), 0)
	dtOff := nextPos
	nextPos += len(dtBytes)

	// GPSIFD (4 entries: LatRef, Lat, LonRef, Lon) -> 2 + 4*12 + 4 = 54 bytes
	gpsIFDOff := nextPos
	nextPos += 54
	latValsOff := nextPos
	nextPos += 24 // 3 rationals
	lonValsOff := nextPos
	nextPos += 24 // 3 rationals

	ifd1Off := 0
	thumbOff := 0
	if len(thumb) > 0 {
		ifd1Off = nextPos
		nextPos += 2 + 2*12 + 4
		thumbOff = nextPos
	}

	writeEntry := func(tag, typ uint16, count, valOrOff uint32) {
		_ = binary.Write(&buf, bo, tag)
		_ = binary.Write(&buf, bo, typ)
		_ = binary.Write(&buf, bo, count)
		_ = binary.Write(&buf, bo, valOrOff)
	}
	packASCII4 := func(s string) uint32 {
		var b [4]byte
		copy(b[:], s)
		return bo.Uint32(b[:])
	}
	writeRational := func(v float64) {
		den := uint32(10000)
		num := uint32(math.Round(v * float64(den)))
		_ = binary.Write(&buf, bo, num)
		_ = binary.Write(&buf, bo, den)
	}

	// Write IFD0
	_ = binary.Write(&buf, bo, uint16(4))
	writeEntry(0x010F, 2, uint32(len(makeBytes)), uint32(makeOff))
	writeEntry(0x0112, 3, 1, 6) // Orientation 6 (90 CW)
	writeEntry(0x8769, 4, 1, uint32(exifIFDOff))
	writeEntry(0x8825, 4, 1, uint32(gpsIFDOff))
	_ = binary.Write(&buf, bo, uint32(ifd1Off))

	// Make bytes
	buf.Write(makeBytes)

	// ExifIFD
	_ = binary.Write(&buf, bo, uint16(1))
	writeEntry(0x9003, 2, uint32(len(dtBytes)), uint32(dtOff))
	_ = binary.Write(&buf, bo, uint32(0))
	buf.Write(dtBytes)

	// GPSIFD
	_ = binary.Write(&buf, bo, uint16(4))
	writeEntry(0x0001, 2, 2, packASCII4(latRef+"\x00"))
	writeEntry(0x0002, 5, 3, uint32(latValsOff))
	writeEntry(0x0003, 2, 2, packASCII4(lonRef+"\x00"))
	writeEntry(0x0004, 5, 3, uint32(lonValsOff))
	_ = binary.Write(&buf, bo, uint32(0))

	writeRational(latDeg)
	writeRational(latMin)
	writeRational(latSec)
	writeRational(lonDeg)
	writeRational(lonMin)
	writeRational(lonSec)

	if len(thumb) > 0 {
		_ = binary.Write(&buf, bo, uint16(2))
		writeEntry(0x0201, 4, 1, uint32(thumbOff))
		writeEntry(0x0202, 4, 1, uint32(len(thumb)))
		_ = binary.Write(&buf, bo, uint32(0))
		buf.Write(thumb)
	}
	return buf.Bytes()
}

func makeSmallJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 100, A: 255})
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 85})
	return b.Bytes()
}

func buildTestJPEGWithEXIF(tiff []byte) []byte {
	raw := makeSmallJPEG()
	// Insert APP1 segment right after SOI (FF D8)
	var out bytes.Buffer
	out.Write(raw[:2])
	app1Payload := append([]byte("Exif\x00\x00"), tiff...)
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(app1Payload)+2))
	out.Write(app1Payload)
	out.Write(raw[2:])
	return out.Bytes()
}

func wrapBox(typ string, payload []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(8+len(payload)))
	b.WriteString(typ)
	b.Write(payload)
	return b.Bytes()
}

func TestParseJPEGWithEXIF(t *testing.T) {
	thumb := makeSmallJPEG()
	// San Francisco: 37° 46' 29.64" N, 122° 25' 9.84" W -> ~37.7749, -122.4194
	tiff := buildTestTIFF(37, 46, 29.64, "N", 122, 25, 9.84, "W", "2025:07:14 10:30:00", thumb)
	jpg := buildTestJPEGWithEXIF(tiff)

	meta, err := ParseJPEG(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("ParseJPEG error: %v", err)
	}
	if !meta.HasGPS {
		t.Fatalf("expected GPS coordinates")
	}
	if math.Abs(meta.Lat-37.7749) > 0.001 || math.Abs(meta.Lon-(-122.4194)) > 0.001 {
		t.Fatalf("unexpected coords: %f, %f", meta.Lat, meta.Lon)
	}
	if meta.TakenAt.Format("2006-01-02 15:04:05") != "2025-07-14 10:30:00" {
		t.Fatalf("unexpected TakenAt: %v", meta.TakenAt)
	}
	if meta.Orientation != 6 {
		t.Fatalf("expected orientation 6, got %d", meta.Orientation)
	}
	if meta.CameraMake != "TestCam" {
		t.Fatalf("expected TestCam, got %q", meta.CameraMake)
	}
	if len(meta.ThumbBytes) == 0 {
		t.Fatalf("expected embedded thumbnail bytes")
	}
}

func TestParsePNGWithEXIF(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	raw := pngBuf.Bytes()

	// Insert eXIf chunk after IHDR (8 sig + 4 len + 4 type + 13 data + 4 crc = 33 bytes)
	tiff := buildTestTIFF(48, 51, 24.0, "N", 2, 21, 7.0, "E", "2025:08:01 18:15:00", nil)
	var out bytes.Buffer
	out.Write(raw[:33])
	_ = binary.Write(&out, binary.BigEndian, uint32(len(tiff)))
	out.WriteString("eXIf")
	out.Write(tiff)
	_ = binary.Write(&out, binary.BigEndian, uint32(0)) // dummy CRC (ignored by reader)
	out.Write(raw[33:])

	meta, err := ParsePNG(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("ParsePNG error: %v", err)
	}
	if !meta.HasGPS || math.Abs(meta.Lat-48.8566) > 0.01 || math.Abs(meta.Lon-2.3519) > 0.01 {
		t.Fatalf("unexpected PNG GPS: has=%v lat=%f lon=%f", meta.HasGPS, meta.Lat, meta.Lon)
	}
	if meta.Width != 10 || meta.Height != 10 {
		t.Fatalf("unexpected PNG dims: %dx%d", meta.Width, meta.Height)
	}
}

func TestParseHEIC(t *testing.T) {
	// Build a minimal valid HEIC with ftyp + meta(iinf(infe "Exif"), iloc) + exif payload at end
	tiff := buildTestTIFF(35, 40, 34.0, "N", 139, 46, 0.0, "E", "2025:04:10 09:00:00", makeSmallJPEG())
	var exifPayload bytes.Buffer
	_ = binary.Write(&exifPayload, binary.BigEndian, uint32(6)) // skip "Exif\x00\x00"
	exifPayload.WriteString("Exif\x00\x00")
	exifPayload.Write(tiff)

	ftyp := wrapBox("ftyp", []byte("heic\x00\x00\x00\x00heicmif1"))

	// infe version 2: [ver=2, flags=0,0,0][itemID=7 (u16)][prot=0 (u16)]["Exif"]
	var infeBody bytes.Buffer
	infeBody.Write([]byte{2, 0, 0, 0})
	_ = binary.Write(&infeBody, binary.BigEndian, uint16(7))
	_ = binary.Write(&infeBody, binary.BigEndian, uint16(0))
	infeBody.WriteString("Exif")
	infeBox := wrapBox("infe", infeBody.Bytes())

	var iinfBody bytes.Buffer
	iinfBody.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&iinfBody, binary.BigEndian, uint16(1))
	iinfBody.Write(infeBox)
	iinfBox := wrapBox("iinf", iinfBody.Bytes())

	// Calculate where exifPayload will live in the file:
	// ftyp + metaHeader(8) + metaFullBox(4) + iinfBox + ilocBox (we'll build iloc with known size)
	buildILOC := func(absOffset uint32) []byte {
		var b bytes.Buffer
		b.Write([]byte{0, 0, 0, 0})                       // version 0
		b.WriteByte((4 << 4) | 4)                         // offset_size=4, length_size=4
		b.WriteByte(0)                                    // base_offset_size=0
		_ = binary.Write(&b, binary.BigEndian, uint16(1)) // item_count=1
		_ = binary.Write(&b, binary.BigEndian, uint16(7)) // item_ID=7
		_ = binary.Write(&b, binary.BigEndian, uint16(0)) // data_ref_idx=0
		_ = binary.Write(&b, binary.BigEndian, uint16(1)) // extent_count=1
		_ = binary.Write(&b, binary.BigEndian, absOffset)
		_ = binary.Write(&b, binary.BigEndian, uint32(exifPayload.Len()))
		return wrapBox("iloc", b.Bytes())
	}

	dummyILOC := buildILOC(0)
	metaPayloadLen := 4 + len(iinfBox) + len(dummyILOC)
	exifAbsOffset := uint32(len(ftyp) + 8 + metaPayloadLen)
	realILOC := buildILOC(exifAbsOffset)

	var metaBody bytes.Buffer
	metaBody.Write([]byte{0, 0, 0, 0})
	metaBody.Write(iinfBox)
	metaBody.Write(realILOC)
	metaBox := wrapBox("meta", metaBody.Bytes())

	var file bytes.Buffer
	file.Write(ftyp)
	file.Write(metaBox)
	file.Write(exifPayload.Bytes())

	meta, err := ParseHEIC(bytes.NewReader(file.Bytes()), int64(file.Len()))
	if err != nil {
		t.Fatalf("ParseHEIC error: %v", err)
	}
	if !meta.HasGPS || math.Abs(meta.Lat-35.6761) > 0.01 || math.Abs(meta.Lon-139.7666) > 0.01 {
		t.Fatalf("unexpected HEIC GPS: has=%v lat=%f lon=%f", meta.HasGPS, meta.Lat, meta.Lon)
	}
	if meta.TakenAt.Format("2006-01-02") != "2025-04-10" {
		t.Fatalf("unexpected HEIC date: %v", meta.TakenAt)
	}
	if len(meta.ThumbBytes) == 0 {
		t.Fatalf("expected embedded HEIC thumbnail")
	}
}

func TestParseVideoMOVAndMP4(t *testing.T) {
	// 1. Apple MOV with moov -> meta(keys + ilst)
	var keysBody bytes.Buffer
	keysBody.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&keysBody, binary.BigEndian, uint32(2))
	writeKey := func(k string) {
		_ = binary.Write(&keysBody, binary.BigEndian, uint32(8+len(k)))
		keysBody.WriteString("mdta")
		keysBody.WriteString(k)
	}
	writeKey("com.apple.quicktime.location.ISO6709")
	writeKey("com.apple.quicktime.creationdate")
	keysBox := wrapBox("keys", keysBody.Bytes())

	makeDataAtom := func(val string) []byte {
		var d bytes.Buffer
		d.Write([]byte{0, 0, 0, 1, 0, 0, 0, 0}) // UTF-8 type + locale
		d.WriteString(val)
		return wrapBox("data", d.Bytes())
	}
	var ilstBody bytes.Buffer
	ilstBody.Write(wrapBox("\x00\x00\x00\x01", makeDataAtom("+51.5074-000.1278+015.0/")))
	ilstBody.Write(wrapBox("\x00\x00\x00\x02", makeDataAtom("2025-06-20T14:22:00+0100")))
	ilstBox := wrapBox("ilst", ilstBody.Bytes())

	metaBox := wrapBox("meta", append(append([]byte{0, 0, 0, 0}, keysBox...), ilstBox...))
	moovBox := wrapBox("moov", metaBox)
	mdatBox := wrapBox("mdat", make([]byte, 1024))
	movFile := append(mdatBox, moovBox...)

	meta, err := ParseVideo(bytes.NewReader(movFile), int64(len(movFile)))
	if err != nil {
		t.Fatalf("ParseVideo MOV error: %v", err)
	}
	if !meta.HasGPS || math.Abs(meta.Lat-51.5074) > 0.001 || math.Abs(meta.Lon-(-0.1278)) > 0.001 {
		t.Fatalf("unexpected MOV GPS: %+v", meta)
	}
	if meta.TakenAt.Year() != 2025 || meta.TakenAt.Month() != time.June || meta.TakenAt.Day() != 20 {
		t.Fatalf("unexpected MOV date: %v", meta.TakenAt)
	}

	// 2. Android MP4 with moov -> udta -> ©xyz
	var xyzPayload bytes.Buffer
	locStr := "-33.8688+151.2093/"
	_ = binary.Write(&xyzPayload, binary.BigEndian, uint16(len(locStr)))
	_ = binary.Write(&xyzPayload, binary.BigEndian, uint16(0x15C7))
	xyzPayload.WriteString(locStr)
	udtaBox := wrapBox("udta", wrapBox("\xa9xyz", xyzPayload.Bytes()))
	mp4File := wrapBox("moov", udtaBox)

	meta2, err := ParseVideo(bytes.NewReader(mp4File), int64(len(mp4File)))
	if err != nil {
		t.Fatalf("ParseVideo MP4 error: %v", err)
	}
	if !meta2.HasGPS || math.Abs(meta2.Lat-(-33.8688)) > 0.001 || math.Abs(meta2.Lon-151.2093) > 0.001 {
		t.Fatalf("unexpected MP4 GPS: %+v", meta2)
	}
}

func TestScanDirectoryMixedFormats(t *testing.T) {
	dir := t.TempDir()
	tiff := buildTestTIFF(40, 42, 46.0, "N", 74, 0, 22.0, "W", "2025:05:01 12:00:00", nil)
	if err := os.WriteFile(filepath.Join(dir, "nyc.jpg"), buildTestJPEGWithEXIF(tiff), 0o644); err != nil {
		t.Fatal(err)
	}
	// Plain JPEG without GPS
	if err := os.WriteFile(filepath.Join(dir, "nogps.jpg"), makeSmallJPEG(), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ignored text file
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ScanDirectory(dir, true, nil)
	if err != nil {
		t.Fatalf("ScanDirectory failed: %v", err)
	}
	if res.Total != 2 || res.WithGPS != 1 || res.WithoutGPS != 1 {
		t.Fatalf("unexpected scan counts: %+v", res)
	}
}

func TestCloudOnlySkipAndHydrate(t *testing.T) {
	dir := t.TempDir()
	tiff := buildTestTIFF(48, 51, 24.0, "N", 2, 21, 7.0, "E", "2025:09:05 14:00:00", nil)
	cloudPath := filepath.Join(dir, "cloud_paris.jpg")
	localPath := filepath.Join(dir, "local_nyc.jpg")
	if err := os.WriteFile(cloudPath, buildTestJPEGWithEXIF(tiff), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, makeSmallJPEG(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate Windows marking cloud_paris.jpg as online-only
	testCloudDetector = func(path string, logicalSize int64) (bool, string) {
		if strings.HasSuffix(path, "cloud_paris.jpg") {
			return true, "cloud"
		}
		return false, "local"
	}
	defer func() { testCloudDetector = nil }()

	res, err := ScanDirectory(dir, true, nil)
	if err != nil {
		t.Fatalf("ScanDirectory failed: %v", err)
	}
	if res.Cached != 1 || res.CloudOnly != 1 || res.WithGPS != 0 {
		t.Fatalf("expected 1 cached (0 GPS) + 1 cloud-only (skipped EXIF read), got %+v", res)
	}

	var cloudItem MediaItem
	for _, it := range res.Items {
		if it.Name == "cloud_paris.jpg" {
			cloudItem = it
		}
	}
	if !cloudItem.CloudOnly || cloudItem.HasGPS {
		t.Fatalf("cloud-only item should not have been opened during scan: %+v", cloudItem)
	}

	// Hydrate on demand -> should now read EXIF GPS & clear CloudOnly
	hydrated, err := HydrateAndInspect(context.Background(), cloudItem)
	if err != nil {
		t.Fatalf("HydrateAndInspect failed: %v", err)
	}
	if hydrated.CloudOnly || !hydrated.HasGPS || math.Abs(hydrated.Lat-48.8566) > 0.01 {
		t.Fatalf("expected hydrated item with Paris GPS, got %+v", hydrated)
	}
}
