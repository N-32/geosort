package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ParsedMeta holds metadata extracted from a photo or video file.
type ParsedMeta struct {
	HasGPS      bool
	Lat         float64
	Lon         float64
	Altitude    float64
	HasAltitude bool
	TakenAt     time.Time
	DateSource  string // "exif", "quicktime", "xmp", "mtime"
	CameraMake  string
	CameraModel string
	Orientation int
	Width       int
	Height      int
	ThumbBytes  []byte // Optional embedded JPEG thumbnail (e.g. EXIF IFD1)
}

var (
	errNotTIFF = errors.New("not a valid TIFF header")
)

// ParseJPEG reads EXIF (APP1) and XMP metadata from a JPEG stream without reading the whole file.
func ParseJPEG(r io.Reader) (ParsedMeta, error) {
	var meta ParsedMeta
	meta.Orientation = 1

	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return meta, err
	}
	if header[0] != 0xFF || header[1] != 0xD8 {
		return meta, errors.New("not a JPEG")
	}

	var xmpBuf []byte
	for {
		// Find next marker (0xFF followed by non-0xFF)
		var b [1]byte
		for {
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return meta, nil
			}
			if b[0] == 0xFF {
				break
			}
		}
		var marker [1]byte
		for {
			if _, err := io.ReadFull(r, marker[:]); err != nil {
				return meta, nil
			}
			if marker[0] != 0xFF {
				break
			}
		}
		m := marker[0]
		// End of image or start of scan (no more metadata markers after SOS)
		if m == 0xD9 || m == 0xDA {
			break
		}
		// Standalone markers without length
		if m == 0x00 || m == 0x01 || (m >= 0xD0 && m <= 0xD7) {
			continue
		}

		var lenBuf [2]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			break
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:])) - 2
		if segLen < 0 {
			break
		}

		// SOF0 / SOF2 markers for image dimensions
		if (m == 0xC0 || m == 0xC1 || m == 0xC2) && segLen >= 5 {
			buf := make([]byte, segLen)
			if _, err := io.ReadFull(r, buf); err != nil {
				break
			}
			if meta.Height == 0 && meta.Width == 0 {
				meta.Height = int(binary.BigEndian.Uint16(buf[1:3]))
				meta.Width = int(binary.BigEndian.Uint16(buf[3:5]))
			}
			continue
		}

		// APP1 (EXIF or XMP)
		if m == 0xE1 && segLen > 0 && segLen <= 4*1024*1024 {
			buf := make([]byte, segLen)
			if _, err := io.ReadFull(r, buf); err != nil {
				break
			}
			if bytes.HasPrefix(buf, []byte("Exif\x00\x00")) && len(buf) > 6 {
				if exifMeta, err := ParseTIFF(buf[6:]); err == nil {
					mergeMeta(&meta, exifMeta)
				}
			} else if bytes.HasPrefix(buf, []byte("http://ns.adobe.com/xap/1.0/\x00")) {
				xmpBuf = buf[29:]
			}
			continue
		}

		// Skip all other segments
		if _, err := io.CopyN(io.Discard, r, int64(segLen)); err != nil {
			break
		}
	}

	if len(xmpBuf) > 0 && (!meta.HasGPS || meta.TakenAt.IsZero()) {
		xmpMeta := ParseXMP(xmpBuf)
		mergeMeta(&meta, xmpMeta)
	}
	return meta, nil
}

// ParsePNG reads IHDR dimensions, eXIf chunk, and XMP tEXt/iTXt chunks from a PNG file.
func ParsePNG(r io.Reader) (ParsedMeta, error) {
	var meta ParsedMeta
	meta.Orientation = 1

	var sig [8]byte
	if _, err := io.ReadFull(r, sig[:]); err != nil {
		return meta, err
	}
	if !bytes.Equal(sig[:], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}) {
		return meta, errors.New("not a PNG")
	}

	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break
		}
		chunkLen := int64(binary.BigEndian.Uint32(hdr[0:4]))
		chunkType := string(hdr[4:8])
		if chunkLen < 0 || chunkLen > 32*1024*1024 {
			break
		}

		switch chunkType {
		case "IHDR":
			if chunkLen >= 8 {
				buf := make([]byte, chunkLen)
				if _, err := io.ReadFull(r, buf); err != nil {
					return meta, nil
				}
				meta.Width = int(binary.BigEndian.Uint32(buf[0:4]))
				meta.Height = int(binary.BigEndian.Uint32(buf[4:8]))
				_, _ = io.CopyN(io.Discard, r, 4) // CRC
				continue
			}
		case "eXIf":
			if chunkLen > 8 && chunkLen <= 4*1024*1024 {
				buf := make([]byte, chunkLen)
				if _, err := io.ReadFull(r, buf); err != nil {
					return meta, nil
				}
				if exifMeta, err := ParseTIFF(buf); err == nil {
					mergeMeta(&meta, exifMeta)
				}
				_, _ = io.CopyN(io.Discard, r, 4)
				continue
			}
		case "tEXt", "iTXt":
			if chunkLen > 0 && chunkLen <= 2*1024*1024 {
				buf := make([]byte, chunkLen)
				if _, err := io.ReadFull(r, buf); err != nil {
					return meta, nil
				}
				if bytes.Contains(buf, []byte("x:xmpmeta")) || bytes.Contains(buf, []byte("rdf:RDF")) {
					mergeMeta(&meta, ParseXMP(buf))
				}
				_, _ = io.CopyN(io.Discard, r, 4)
				continue
			}
		case "IEND":
			return meta, nil
		}

		// Skip chunk payload + 4-byte CRC
		if _, err := io.CopyN(io.Discard, r, chunkLen+4); err != nil {
			break
		}
	}
	return meta, nil
}

// ParseTIFF parses a raw TIFF block (as found in JPEG APP1, PNG eXIf, or HEIC Exif item).
func ParseTIFF(data []byte) (ParsedMeta, error) {
	var meta ParsedMeta
	meta.Orientation = 1

	if len(data) < 8 {
		return meta, errNotTIFF
	}

	var bo binary.ByteOrder
	switch string(data[0:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return meta, errNotTIFF
	}

	if bo.Uint16(data[2:4]) != 42 {
		return meta, errNotTIFF
	}

	ifd0Offset := int(bo.Uint32(data[4:8]))
	if ifd0Offset < 8 || ifd0Offset >= len(data) {
		return meta, errNotTIFF
	}

	var exifOffset, gpsOffset int
	var dtModify, dtOrig, dtCreate, tzOffset string
	var latRef, lonRef string
	var latVals, lonVals []float64
	var altRef byte
	var altVal float64
	var hasAlt bool
	var gpsDate string
	var gpsTime []float64

	nextIFD := parseIFD(data, bo, ifd0Offset, func(tag uint16, typ uint16, count uint32, valBytes []byte) {
		switch tag {
		case 0x010F: // Make
			meta.CameraMake = readExifString(valBytes)
		case 0x0110: // Model
			meta.CameraModel = readExifString(valBytes)
		case 0x0112: // Orientation
			if v, ok := readExifUint(bo, typ, valBytes); ok && v >= 1 && v <= 8 {
				meta.Orientation = int(v)
			}
		case 0x0132: // DateTime
			dtModify = readExifString(valBytes)
		case 0x8769: // ExifIFD
			if v, ok := readExifUint(bo, typ, valBytes); ok {
				exifOffset = int(v)
			}
		case 0x8825: // GPSInfoIFD
			if v, ok := readExifUint(bo, typ, valBytes); ok {
				gpsOffset = int(v)
			}
		}
	})

	// Parse Exif sub-IFD
	if exifOffset > 0 && exifOffset < len(data) {
		parseIFD(data, bo, exifOffset, func(tag uint16, typ uint16, count uint32, valBytes []byte) {
			switch tag {
			case 0x9003: // DateTimeOriginal
				dtOrig = readExifString(valBytes)
			case 0x9004: // CreateDate / DateTimeDigitized
				dtCreate = readExifString(valBytes)
			case 0x9011: // OffsetTimeOriginal
				tzOffset = readExifString(valBytes)
			case 0x9012: // OffsetTimeDigitized
				if tzOffset == "" {
					tzOffset = readExifString(valBytes)
				}
			case 0xA002: // PixelXDimension
				if v, ok := readExifUint(bo, typ, valBytes); ok && meta.Width == 0 {
					meta.Width = int(v)
				}
			case 0xA003: // PixelYDimension
				if v, ok := readExifUint(bo, typ, valBytes); ok && meta.Height == 0 {
					meta.Height = int(v)
				}
			}
		})
	}

	// Parse GPS sub-IFD
	if gpsOffset > 0 && gpsOffset < len(data) {
		parseIFD(data, bo, gpsOffset, func(tag uint16, typ uint16, count uint32, valBytes []byte) {
			switch tag {
			case 0x0001: // GPSLatitudeRef
				latRef = strings.ToUpper(readExifString(valBytes))
			case 0x0002: // GPSLatitude
				latVals = readExifRationals(bo, typ, count, valBytes)
			case 0x0003: // GPSLongitudeRef
				lonRef = strings.ToUpper(readExifString(valBytes))
			case 0x0004: // GPSLongitude
				lonVals = readExifRationals(bo, typ, count, valBytes)
			case 0x0005: // GPSAltitudeRef
				if len(valBytes) > 0 {
					altRef = valBytes[0]
				}
			case 0x0006: // GPSAltitude
				rats := readExifRationals(bo, typ, count, valBytes)
				if len(rats) >= 1 && !math.IsNaN(rats[0]) {
					altVal = rats[0]
					hasAlt = true
				}
			case 0x0007: // GPSTimeStamp
				gpsTime = readExifRationals(bo, typ, count, valBytes)
			case 0x001D: // GPSDateStamp
				gpsDate = readExifString(valBytes)
			}
		})
	}

	// Parse IFD1 for optional embedded JPEG thumbnail
	if nextIFD > 0 && nextIFD < len(data) {
		var thumbOff, thumbLen int
		parseIFD(data, bo, nextIFD, func(tag uint16, typ uint16, count uint32, valBytes []byte) {
			switch tag {
			case 0x0201: // JPEGInterchangeFormat
				if v, ok := readExifUint(bo, typ, valBytes); ok {
					thumbOff = int(v)
				}
			case 0x0202: // JPEGInterchangeFormatLength
				if v, ok := readExifUint(bo, typ, valBytes); ok {
					thumbLen = int(v)
				}
			}
		})
		if thumbOff > 0 && thumbLen > 100 && thumbOff+thumbLen <= len(data) {
			tb := data[thumbOff : thumbOff+thumbLen]
			if len(tb) >= 2 && tb[0] == 0xFF && tb[1] == 0xD8 {
				meta.ThumbBytes = append([]byte(nil), tb...)
			}
		}
	}

	// Assemble GPS coordinates
	if len(latVals) >= 3 && len(lonVals) >= 3 {
		lat := dmsToDecimal(latVals[0], latVals[1], latVals[2], latRef == "S")
		lon := dmsToDecimal(lonVals[0], lonVals[1], lonVals[2], lonRef == "W")
		if isValidCoords(lat, lon) {
			meta.HasGPS = true
			meta.Lat = lat
			meta.Lon = lon
			if hasAlt {
				if altRef == 1 {
					altVal = -altVal
				}
				meta.Altitude = altVal
				meta.HasAltitude = true
			}
		}
	}

	// Assemble capture date
	for _, candidate := range []string{dtOrig, dtCreate, dtModify} {
		if t, ok := parseExifDate(candidate, tzOffset); ok {
			meta.TakenAt = t
			meta.DateSource = "exif"
			break
		}
	}
	if meta.TakenAt.IsZero() && gpsDate != "" {
		if t, ok := parseGPSDate(gpsDate, gpsTime); ok {
			meta.TakenAt = t
			meta.DateSource = "exif"
		}
	}

	return meta, nil
}

func parseIFD(data []byte, bo binary.ByteOrder, offset int, visit func(tag uint16, typ uint16, count uint32, valBytes []byte)) int {
	if offset < 0 || offset+2 > len(data) {
		return 0
	}
	numEntries := int(bo.Uint16(data[offset : offset+2]))
	pos := offset + 2
	if numEntries > 512 {
		numEntries = 512
	}
	for i := 0; i < numEntries; i++ {
		if pos+12 > len(data) {
			return 0
		}
		tag := bo.Uint16(data[pos : pos+2])
		typ := bo.Uint16(data[pos+2 : pos+4])
		count := bo.Uint32(data[pos+4 : pos+8])
		unitSize := exifTypeSize(typ)
		if unitSize == 0 || count > 1<<20 {
			pos += 12
			continue
		}
		totalBytes := int64(count) * int64(unitSize)
		var valBytes []byte
		if totalBytes <= 4 {
			valBytes = data[pos+8 : pos+8+int(totalBytes)]
		} else {
			valOffset := int64(bo.Uint32(data[pos+8 : pos+12]))
			if valOffset >= 0 && valOffset+totalBytes <= int64(len(data)) {
				valBytes = data[valOffset : valOffset+totalBytes]
			}
		}
		if len(valBytes) > 0 {
			visit(tag, typ, count, valBytes)
		}
		pos += 12
	}
	if pos+4 <= len(data) {
		return int(bo.Uint32(data[pos : pos+4]))
	}
	return 0
}

func exifTypeSize(typ uint16) int {
	switch typ {
	case 1, 2, 6, 7: // BYTE, ASCII, SBYTE, UNDEFINED
		return 1
	case 3, 8: // SHORT, SSHORT
		return 2
	case 4, 9, 11: // LONG, SLONG, FLOAT
		return 4
	case 5, 10, 12: // RATIONAL, SRATIONAL, DOUBLE
		return 8
	default:
		return 0
	}
}

func readExifString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return strings.TrimSpace(string(b))
}

func readExifUint(bo binary.ByteOrder, typ uint16, b []byte) (uint32, bool) {
	switch typ {
	case 1:
		if len(b) >= 1 {
			return uint32(b[0]), true
		}
	case 3:
		if len(b) >= 2 {
			return uint32(bo.Uint16(b[:2])), true
		}
	case 4:
		if len(b) >= 4 {
			return bo.Uint32(b[:4]), true
		}
	}
	return 0, false
}

func readExifRationals(bo binary.ByteOrder, typ uint16, count uint32, b []byte) []float64 {
	if typ != 5 && typ != 10 {
		return nil
	}
	n := int(count)
	if n > len(b)/8 {
		n = len(b) / 8
	}
	out := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		off := i * 8
		if typ == 5 {
			num := bo.Uint32(b[off : off+4])
			den := bo.Uint32(b[off+4 : off+8])
			if den == 0 {
				out = append(out, math.NaN())
			} else {
				out = append(out, float64(num)/float64(den))
			}
		} else {
			num := int32(bo.Uint32(b[off : off+4]))
			den := int32(bo.Uint32(b[off+4 : off+8]))
			if den == 0 {
				out = append(out, math.NaN())
			} else {
				out = append(out, float64(num)/float64(den))
			}
		}
	}
	return out
}

func dmsToDecimal(deg, min, sec float64, negative bool) float64 {
	if math.IsNaN(deg) || math.IsNaN(min) || math.IsNaN(sec) {
		return math.NaN()
	}
	v := deg + min/60.0 + sec/3600.0
	if negative {
		v = -v
	}
	return v
}

func isValidCoords(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return false
	}
	// Reject Null Island (0, 0) which cameras emit when GPS fix was absent
	if math.Abs(lat) < 1e-6 && math.Abs(lon) < 1e-6 {
		return false
	}
	return true
}

func parseExifDate(s, tzOffset string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 19 || strings.HasPrefix(s, "0000:00:00") {
		return time.Time{}, false
	}
	if tzOffset != "" {
		tz := strings.TrimSpace(tzOffset)
		if t, err := time.Parse("2006:01:02 15:04:05-07:00", s+tz); err == nil {
			return t, true
		}
	}
	if t, err := time.ParseInLocation("2006:01:02 15:04:05", s[:19], time.Local); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func parseGPSDate(dateStr string, hms []float64) (time.Time, bool) {
	dateStr = strings.TrimSpace(dateStr)
	t, err := time.Parse("2006:01:02", dateStr)
	if err != nil {
		return time.Time{}, false
	}
	if len(hms) >= 3 && !math.IsNaN(hms[0]) && !math.IsNaN(hms[1]) && !math.IsNaN(hms[2]) {
		t = t.Add(time.Duration(hms[0])*time.Hour + time.Duration(hms[1])*time.Minute + time.Duration(hms[2]*float64(time.Second)))
	}
	return t.UTC(), true
}

var (
	reXMPLat  = regexp.MustCompile(`exif:GPSLatitude(?:="([^"]+)"|>([^<]+)<)`)
	reXMPLon  = regexp.MustCompile(`exif:GPSLongitude(?:="([^"]+)"|>([^<]+)<)`)
	reXMPDate = regexp.MustCompile(`(?:exif:DateTimeOriginal|xmp:CreateDate|photoshop:DateCreated)(?:="([^"]+)"|>([^<]+)<)`)
)

// ParseXMP extracts GPS and capture timestamp from embedded XMP XML payloads.
func ParseXMP(data []byte) ParsedMeta {
	var meta ParsedMeta
	s := string(data)

	latStr := matchFirstGroup(reXMPLat, s)
	lonStr := matchFirstGroup(reXMPLon, s)
	if latStr != "" && lonStr != "" {
		lat, ok1 := parseXMPCoord(latStr)
		lon, ok2 := parseXMPCoord(lonStr)
		if ok1 && ok2 && isValidCoords(lat, lon) {
			meta.HasGPS = true
			meta.Lat = lat
			meta.Lon = lon
		}
	}

	if dtStr := matchFirstGroup(reXMPDate, s); dtStr != "" {
		if t, ok := parseFlexibleTime(dtStr); ok {
			meta.TakenAt = t
			meta.DateSource = "xmp"
		}
	}
	return meta
}

func matchFirstGroup(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if len(m) < 3 {
		return ""
	}
	if m[1] != "" {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(m[2])
}

func parseXMPCoord(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	neg := false
	last := s[len(s)-1]
	switch last {
	case 'S', 's', 'W', 'w':
		neg = true
		s = s[:len(s)-1]
	case 'N', 'n', 'E', 'e':
		s = s[:len(s)-1]
	}
	parts := strings.Split(s, ",")
	if len(parts) == 1 {
		v, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			return 0, false
		}
		if neg && v > 0 {
			v = -v
		}
		return v, true
	}
	if len(parts) == 2 {
		deg, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		min, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 != nil || err2 != nil {
			return 0, false
		}
		return dmsToDecimal(deg, min, 0, neg), true
	}
	if len(parts) >= 3 {
		deg, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		min, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		sec, err3 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return 0, false
		}
		return dmsToDecimal(deg, min, sec, neg), true
	}
	return 0, false
}

func parseFlexibleTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.999999-0700",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
		"2006:01:02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if strings.Contains(layout, "07") || strings.Contains(layout, "Z") {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
		} else {
			if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

func mergeMeta(dst *ParsedMeta, src ParsedMeta) {
	if !dst.HasGPS && src.HasGPS {
		dst.HasGPS = true
		dst.Lat = src.Lat
		dst.Lon = src.Lon
		dst.Altitude = src.Altitude
		dst.HasAltitude = src.HasAltitude
	}
	if dst.TakenAt.IsZero() && !src.TakenAt.IsZero() {
		dst.TakenAt = src.TakenAt
		dst.DateSource = src.DateSource
	}
	if dst.CameraMake == "" && src.CameraMake != "" {
		dst.CameraMake = src.CameraMake
	}
	if dst.CameraModel == "" && src.CameraModel != "" {
		dst.CameraModel = src.CameraModel
	}
	if dst.Orientation <= 1 && src.Orientation > 1 {
		dst.Orientation = src.Orientation
	}
	if dst.Width == 0 && src.Width > 0 {
		dst.Width = src.Width
	}
	if dst.Height == 0 && src.Height > 0 {
		dst.Height = src.Height
	}
	if len(dst.ThumbBytes) == 0 && len(src.ThumbBytes) > 0 {
		dst.ThumbBytes = src.ThumbBytes
	}
}
