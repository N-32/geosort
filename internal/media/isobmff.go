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

type boxHeader struct {
	typ        string
	start      int64
	dataStart  int64
	end        int64
	headerSize int64
}

func readBoxHeader(rs io.ReadSeeker, pos, limit int64) (boxHeader, bool) {
	if pos+8 > limit {
		return boxHeader{}, false
	}
	if _, err := rs.Seek(pos, io.SeekStart); err != nil {
		return boxHeader{}, false
	}
	var buf [8]byte
	if _, err := io.ReadFull(rs, buf[:]); err != nil {
		return boxHeader{}, false
	}
	size := int64(binary.BigEndian.Uint32(buf[0:4]))
	typ := string(buf[4:8])
	hdrSize := int64(8)

	if size == 1 {
		if pos+16 > limit {
			return boxHeader{}, false
		}
		var ext [8]byte
		if _, err := io.ReadFull(rs, ext[:]); err != nil {
			return boxHeader{}, false
		}
		size = int64(binary.BigEndian.Uint64(ext[:]))
		hdrSize = 16
	} else if size == 0 {
		size = limit - pos
	}

	if size < hdrSize || pos+size > limit {
		return boxHeader{}, false
	}
	return boxHeader{
		typ:        typ,
		start:      pos,
		dataStart:  pos + hdrSize,
		end:        pos + size,
		headerSize: hdrSize,
	}, true
}

// ParseHEIC extracts EXIF (GPS, capture date, camera, orientation, embedded thumb) and dimensions from HEIC/HEIF files.
func ParseHEIC(rs io.ReadSeeker, fileSize int64) (ParsedMeta, error) {
	var meta ParsedMeta
	meta.Orientation = 1

	pos := int64(0)
	for pos < fileSize {
		box, ok := readBoxHeader(rs, pos, fileSize)
		if !ok {
			break
		}
		if box.typ == "meta" {
			// ISOBMFF meta box is a FullBox (4-byte version+flags)
			if err := parseHEICMetaBox(rs, box.dataStart+4, box.end, fileSize, &meta); err == nil {
				if meta.HasGPS || !meta.TakenAt.IsZero() {
					break
				}
			}
		}
		pos = box.end
	}
	return meta, nil
}

type ilocExtent struct {
	offset uint64
	length uint64
}

type ilocItem struct {
	itemID             uint32
	constructionMethod byte
	baseOffset         uint64
	extents            []ilocExtent
}

func parseHEICMetaBox(rs io.ReadSeeker, start, end, fileSize int64, meta *ParsedMeta) error {
	var exifItemID uint32
	var foundExifID bool
	var items map[uint32]ilocItem
	var idatDataStart int64

	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		switch box.typ {
		case "iinf":
			if id, ok := parseIINF(rs, box.dataStart, box.end); ok {
				exifItemID = id
				foundExifID = true
			}
		case "iloc":
			if parsed, err := parseILOC(rs, box.dataStart, box.end); err == nil {
				items = parsed
			}
		case "idat":
			idatDataStart = box.dataStart
		case "iprp":
			parseIPRP(rs, box.dataStart, box.end, meta)
		}
		pos = box.end
	}

	if !foundExifID || items == nil {
		return errors.New("no exif item in HEIC")
	}
	item, ok := items[exifItemID]
	if !ok || len(item.extents) == 0 {
		return errors.New("exif item missing from iloc")
	}

	// Read Exif payload extents (cap at 4 MB for safety)
	var exifData bytes.Buffer
	for _, ext := range item.extents {
		if ext.length == 0 || ext.length > 4*1024*1024 {
			continue
		}
		var absOff int64
		switch item.constructionMethod {
		case 0:
			absOff = int64(item.baseOffset + ext.offset)
		case 1:
			absOff = idatDataStart + int64(item.baseOffset+ext.offset)
		default:
			continue
		}
		if absOff < 0 || absOff+int64(ext.length) > fileSize {
			continue
		}
		if _, err := rs.Seek(absOff, io.SeekStart); err != nil {
			continue
		}
		buf := make([]byte, ext.length)
		if _, err := io.ReadFull(rs, buf); err != nil {
			continue
		}
		exifData.Write(buf)
		if exifData.Len() > 4*1024*1024 {
			break
		}
	}

	raw := exifData.Bytes()
	if len(raw) < 12 {
		return errors.New("exif payload too short")
	}

	// HEIC Exif item starts with 4-byte uint32 exif_tiff_header_offset
	tiffSkip := int(binary.BigEndian.Uint32(raw[0:4]))
	tiffStart := 4 + tiffSkip
	if tiffStart >= len(raw) || (string(raw[tiffStart:min(tiffStart+2, len(raw))]) != "II" && string(raw[tiffStart:min(tiffStart+2, len(raw))]) != "MM") {
		// Fallback: scan first 32 bytes for TIFF signature
		tiffStart = findTIFFSignature(raw)
	}
	if tiffStart < 0 || tiffStart >= len(raw) {
		return errors.New("TIFF header not found in HEIC Exif item")
	}

	exifMeta, err := ParseTIFF(raw[tiffStart:])
	if err != nil {
		return err
	}
	mergeMeta(meta, exifMeta)
	return nil
}

func findTIFFSignature(b []byte) int {
	limit := min(len(b)-4, 64)
	for i := 0; i <= limit; i++ {
		if (b[i] == 'I' && b[i+1] == 'I' && b[i+2] == 0x2A && b[i+3] == 0x00) ||
			(b[i] == 'M' && b[i+1] == 'M' && b[i+2] == 0x00 && b[i+3] == 0x2A) {
			return i
		}
	}
	return -1
}

func parseIINF(rs io.ReadSeeker, start, end int64) (uint32, bool) {
	if end-start < 6 {
		return 0, false
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return 0, false
	}
	var fullHdr [4]byte
	if _, err := io.ReadFull(rs, fullHdr[:]); err != nil {
		return 0, false
	}
	version := fullHdr[0]
	pos := start + 4
	if version == 0 {
		pos += 2 // uint16 entry_count
	} else {
		pos += 4 // uint32 entry_count
	}

	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		if box.typ == "infe" && box.end-box.dataStart >= 12 {
			buf := make([]byte, min(int(box.end-box.dataStart), 64))
			if _, err := rs.Seek(box.dataStart, io.SeekStart); err == nil {
				if _, err := io.ReadFull(rs, buf); err == nil {
					infeVer := buf[0]
					if infeVer == 2 && len(buf) >= 12 {
						itemID := uint32(binary.BigEndian.Uint16(buf[4:6]))
						itemType := string(buf[8:12])
						if itemType == "Exif" {
							return itemID, true
						}
					} else if infeVer >= 3 && len(buf) >= 14 {
						itemID := binary.BigEndian.Uint32(buf[4:8])
						itemType := string(buf[10:14])
						if itemType == "Exif" {
							return itemID, true
						}
					}
				}
			}
		}
		pos = box.end
	}
	return 0, false
}

func parseILOC(rs io.ReadSeeker, start, end int64) (map[uint32]ilocItem, error) {
	size := end - start
	if size < 8 || size > 4*1024*1024 {
		return nil, errors.New("invalid iloc size")
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(rs, buf); err != nil {
		return nil, err
	}

	version := buf[0]
	offsetSize := int(buf[4] >> 4)
	lengthSize := int(buf[4] & 0x0F)
	baseOffsetSize := int(buf[5] >> 4)
	indexSize := 0
	if version == 1 || version == 2 {
		indexSize = int(buf[5] & 0x0F)
	}

	idx := 6
	var itemCount uint32
	if version < 2 {
		if idx+2 > len(buf) {
			return nil, errors.New("truncated iloc")
		}
		itemCount = uint32(binary.BigEndian.Uint16(buf[idx : idx+2]))
		idx += 2
	} else {
		if idx+4 > len(buf) {
			return nil, errors.New("truncated iloc")
		}
		itemCount = binary.BigEndian.Uint32(buf[idx : idx+4])
		idx += 4
	}

	result := make(map[uint32]ilocItem, min(int(itemCount), 1024))
	for i := uint32(0); i < itemCount; i++ {
		var item ilocItem
		if version < 2 {
			if idx+2 > len(buf) {
				break
			}
			item.itemID = uint32(binary.BigEndian.Uint16(buf[idx : idx+2]))
			idx += 2
		} else {
			if idx+4 > len(buf) {
				break
			}
			item.itemID = binary.BigEndian.Uint32(buf[idx : idx+4])
			idx += 4
		}

		if version == 1 || version == 2 {
			if idx+2 > len(buf) {
				break
			}
			item.constructionMethod = buf[idx+1] & 0x0F
			idx += 2
		}

		// data_reference_index
		if idx+2 > len(buf) {
			break
		}
		idx += 2

		bo, ok := readVarUint(buf, &idx, baseOffsetSize)
		if !ok {
			break
		}
		item.baseOffset = bo

		if idx+2 > len(buf) {
			break
		}
		extentCount := int(binary.BigEndian.Uint16(buf[idx : idx+2]))
		idx += 2

		for e := 0; e < extentCount; e++ {
			if (version == 1 || version == 2) && indexSize > 0 {
				if _, ok := readVarUint(buf, &idx, indexSize); !ok {
					break
				}
			}
			off, ok1 := readVarUint(buf, &idx, offsetSize)
			ln, ok2 := readVarUint(buf, &idx, lengthSize)
			if !ok1 || !ok2 {
				break
			}
			item.extents = append(item.extents, ilocExtent{offset: off, length: ln})
		}
		result[item.itemID] = item
	}
	return result, nil
}

func readVarUint(buf []byte, idx *int, size int) (uint64, bool) {
	if size == 0 {
		return 0, true
	}
	if *idx+size > len(buf) {
		return 0, false
	}
	var v uint64
	for i := 0; i < size; i++ {
		v = (v << 8) | uint64(buf[*idx+i])
	}
	*idx += size
	return v, true
}

func parseIPRP(rs io.ReadSeeker, start, end int64, meta *ParsedMeta) {
	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		if box.typ == "ipco" {
			p2 := box.dataStart
			for p2 < box.end {
				sub, ok := readBoxHeader(rs, p2, box.end)
				if !ok {
					break
				}
				if sub.typ == "ispe" && sub.end-sub.dataStart >= 12 {
					var b [12]byte
					if _, err := rs.Seek(sub.dataStart, io.SeekStart); err == nil {
						if _, err := io.ReadFull(rs, b[:]); err == nil {
							w := int(binary.BigEndian.Uint32(b[4:8]))
							h := int(binary.BigEndian.Uint32(b[8:12]))
							if w*h > meta.Width*meta.Height {
								meta.Width = w
								meta.Height = h
							}
						}
					}
				}
				p2 = sub.end
			}
		}
		pos = box.end
	}
}

// ParseVideo extracts GPS coordinates, capture date, and camera info from MP4, MOV, and M4V files.
// It seeks directly over mdat boxes so even multi-gigabyte videos are scanned in < 1 ms.
func ParseVideo(rs io.ReadSeeker, fileSize int64) (ParsedMeta, error) {
	var meta ParsedMeta
	meta.Orientation = 1

	var mvhdTime time.Time
	pos := int64(0)
	for pos < fileSize {
		box, ok := readBoxHeader(rs, pos, fileSize)
		if !ok {
			break
		}
		switch box.typ {
		case "moov":
			parseMoov(rs, box.dataStart, box.end, &meta, &mvhdTime)
		case "uuid":
			if box.end-box.dataStart > 16 && box.end-box.dataStart < 2*1024*1024 {
				buf := make([]byte, box.end-box.dataStart)
				if _, err := rs.Seek(box.dataStart, io.SeekStart); err == nil {
					if _, err := io.ReadFull(rs, buf); err == nil {
						if bytes.Contains(buf, []byte("x:xmpmeta")) || bytes.Contains(buf, []byte("rdf:RDF")) {
							mergeMeta(&meta, ParseXMP(buf))
						}
					}
				}
			}
		}
		pos = box.end
	}

	if meta.TakenAt.IsZero() && !mvhdTime.IsZero() {
		meta.TakenAt = mvhdTime
		meta.DateSource = "quicktime"
	}
	return meta, nil
}

func parseMoov(rs io.ReadSeeker, start, end int64, meta *ParsedMeta, mvhdTime *time.Time) {
	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		switch box.typ {
		case "mvhd":
			if t, ok := parseMVHD(rs, box.dataStart, box.end); ok {
				*mvhdTime = t
			}
		case "meta":
			parseQuickTimeMeta(rs, box.dataStart, box.end, meta)
		case "udta":
			parseUDTA(rs, box.dataStart, box.end, meta)
		}
		pos = box.end
	}
}

func parseMVHD(rs io.ReadSeeker, start, end int64) (time.Time, bool) {
	if end-start < 12 {
		return time.Time{}, false
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return time.Time{}, false
	}
	var buf [20]byte
	n := min(int(end-start), len(buf))
	if _, err := io.ReadFull(rs, buf[:n]); err != nil {
		return time.Time{}, false
	}
	version := buf[0]
	var secs uint64
	if version == 0 && n >= 8 {
		secs = uint64(binary.BigEndian.Uint32(buf[4:8]))
	} else if version == 1 && n >= 12 {
		secs = binary.BigEndian.Uint64(buf[4:12])
	}
	if secs == 0 {
		return time.Time{}, false
	}
	// QuickTime epoch is 1904-01-01 00:00:00 UTC
	epoch1904 := time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	t := epoch1904.Add(time.Duration(secs) * time.Second)
	if t.Year() < 1970 || t.Year() > 2100 {
		return time.Time{}, false
	}
	return t.Local(), true
}

func parseUDTA(rs io.ReadSeeker, start, end int64, meta *ParsedMeta) {
	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		switch box.typ {
		case "meta":
			parseQuickTimeMeta(rs, box.dataStart, box.end, meta)
		case "\xa9xyz":
			if s := readQTTextAtom(rs, box.dataStart, box.end); s != "" {
				applyISO6709(meta, s)
			}
		case "\xa9day":
			if s := readQTTextAtom(rs, box.dataStart, box.end); s != "" {
				if t, ok := parseFlexibleTime(s); ok && meta.TakenAt.IsZero() {
					meta.TakenAt = t
					meta.DateSource = "quicktime"
				}
			}
		case "\xa9mak":
			if s := readQTTextAtom(rs, box.dataStart, box.end); s != "" && meta.CameraMake == "" {
				meta.CameraMake = s
			}
		case "\xa9mod":
			if s := readQTTextAtom(rs, box.dataStart, box.end); s != "" && meta.CameraModel == "" {
				meta.CameraModel = s
			}
		}
		pos = box.end
	}
}

func readQTTextAtom(rs io.ReadSeeker, start, end int64) string {
	size := end - start
	if size <= 0 || size > 4096 {
		return ""
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(rs, buf); err != nil {
		return ""
	}
	// QuickTime international text atom: [uint16 length][uint16 lang][text]
	if len(buf) >= 4 {
		strLen := int(binary.BigEndian.Uint16(buf[0:2]))
		if strLen > 0 && 4+strLen <= len(buf) {
			return strings.TrimSpace(string(buf[4 : 4+strLen]))
		}
	}
	return strings.TrimSpace(strings.TrimRight(string(buf), "\x00"))
}

// parseQuickTimeMeta handles both QuickTime non-FullBox meta and ISO FullBox meta.
func parseQuickTimeMeta(rs io.ReadSeeker, start, end int64, meta *ParsedMeta) {
	if end-start < 12 {
		return
	}
	// Detect whether meta has a 4-byte FullBox version/flags prefix.
	var peek [12]byte
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(rs, peek[:]); err != nil {
		return
	}
	childStart := start
	t1 := string(peek[4:8])
	t2 := string(peek[8:12])
	if t1 != "hdlr" && t1 != "keys" && t1 != "ilst" {
		if t2 == "hdlr" || t2 == "keys" || t2 == "ilst" || (peek[0] == 0 && peek[1] == 0 && peek[2] == 0 && peek[3] == 0) {
			childStart = start + 4
		}
	}

	var keys []string
	var ilstStart, ilstEnd int64

	pos := childStart
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		switch box.typ {
		case "keys":
			keys = parseMDTAKeys(rs, box.dataStart, box.end)
		case "ilst":
			ilstStart = box.dataStart
			ilstEnd = box.end
		}
		pos = box.end
	}

	if ilstStart > 0 && ilstEnd > ilstStart {
		parseILST(rs, ilstStart, ilstEnd, keys, meta)
	}
}

func parseMDTAKeys(rs io.ReadSeeker, start, end int64) []string {
	size := end - start
	if size < 8 || size > 1024*1024 {
		return nil
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(rs, buf); err != nil {
		return nil
	}
	count := int(binary.BigEndian.Uint32(buf[4:8]))
	if count <= 0 || count > 2048 {
		return nil
	}
	keys := make([]string, 0, count)
	idx := 8
	for i := 0; i < count && idx+8 <= len(buf); i++ {
		kSize := int(binary.BigEndian.Uint32(buf[idx : idx+4]))
		if kSize < 8 || idx+kSize > len(buf) {
			break
		}
		keys = append(keys, string(buf[idx+8:idx+kSize]))
		idx += kSize
	}
	return keys
}

func parseILST(rs io.ReadSeeker, start, end int64, keys []string, meta *ParsedMeta) {
	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		// Resolve key name: either 1-based uint32 index into mdta keys, or 4CC atom name
		keyName := box.typ
		idxVal := binary.BigEndian.Uint32([]byte(box.typ))
		if idxVal >= 1 && int(idxVal) <= len(keys) {
			keyName = keys[idxVal-1]
		}

		// Find child "data" atom inside this ilst item
		val := readILSTDataString(rs, box.dataStart, box.end)
		if val != "" {
			switch keyName {
			case "com.apple.quicktime.location.ISO6709", "\xa9xyz":
				applyISO6709(meta, val)
			case "com.apple.quicktime.creationdate", "\xa9day":
				if t, ok := parseFlexibleTime(val); ok {
					meta.TakenAt = t
					meta.DateSource = "quicktime"
				}
			case "com.apple.quicktime.make", "\xa9mak":
				if meta.CameraMake == "" {
					meta.CameraMake = val
				}
			case "com.apple.quicktime.model", "\xa9mod":
				if meta.CameraModel == "" {
					meta.CameraModel = val
				}
			}
		}
		pos = box.end
	}
}

func readILSTDataString(rs io.ReadSeeker, start, end int64) string {
	pos := start
	for pos < end {
		box, ok := readBoxHeader(rs, pos, end)
		if !ok {
			break
		}
		if box.typ == "data" && box.end-box.dataStart > 8 && box.end-box.dataStart < 4096 {
			buf := make([]byte, box.end-box.dataStart)
			if _, err := rs.Seek(box.dataStart, io.SeekStart); err == nil {
				if _, err := io.ReadFull(rs, buf); err == nil {
					// [4-byte type indicator][4-byte locale][UTF-8 bytes]
					return strings.TrimSpace(strings.TrimRight(string(buf[8:]), "\x00"))
				}
			}
		}
		pos = box.end
	}
	return ""
}

var reISO6709 = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)?/?$`)

// ParseISO6709 parses ISO 6709 coordinates (e.g. "+37.7749-122.4194+010.500/").
func ParseISO6709(s string) (lat, lon, alt float64, hasAlt bool, ok bool) {
	s = strings.TrimSpace(s)
	m := reISO6709.FindStringSubmatch(s)
	if len(m) < 3 {
		return 0, 0, 0, false, false
	}
	latVal, ok1 := parseISO6709Component(m[1], 2)
	lonVal, ok2 := parseISO6709Component(m[2], 3)
	if !ok1 || !ok2 || !isValidCoords(latVal, lonVal) {
		return 0, 0, 0, false, false
	}
	if m[3] != "" {
		if a, err := strconv.ParseFloat(m[3], 64); err == nil && !math.IsNaN(a) {
			alt = a
			hasAlt = true
		}
	}
	return latVal, lonVal, alt, hasAlt, true
}

func parseISO6709Component(s string, degDigits int) (float64, bool) {
	if len(s) < 2 {
		return 0, false
	}
	sign := 1.0
	if s[0] == '-' {
		sign = -1.0
	}
	body := s[1:]
	dotIdx := strings.IndexByte(body, '.')
	intPartLen := len(body)
	if dotIdx >= 0 {
		intPartLen = dotIdx
	}

	// DD.ddd / DDD.ddd (decimal degrees — used by iOS and Android)
	if intPartLen <= degDigits {
		v, err := strconv.ParseFloat(body, 64)
		if err != nil {
			return 0, false
		}
		return sign * v, true
	}
	// DDMM.mmm (degrees + decimal minutes)
	if intPartLen == degDigits+2 {
		deg, err1 := strconv.ParseFloat(body[:degDigits], 64)
		minVal, err2 := strconv.ParseFloat(body[degDigits:], 64)
		if err1 != nil || err2 != nil {
			return 0, false
		}
		return sign * (deg + minVal/60.0), true
	}
	// DDMMSS.s (degrees + minutes + seconds)
	if intPartLen == degDigits+4 {
		deg, err1 := strconv.ParseFloat(body[:degDigits], 64)
		minVal, err2 := strconv.ParseFloat(body[degDigits:degDigits+2], 64)
		secVal, err3 := strconv.ParseFloat(body[degDigits+2:], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return 0, false
		}
		return sign * (deg + minVal/60.0 + secVal/3600.0), true
	}
	return 0, false
}

func applyISO6709(meta *ParsedMeta, s string) {
	if lat, lon, alt, hasAlt, ok := ParseISO6709(s); ok {
		meta.HasGPS = true
		meta.Lat = lat
		meta.Lon = lon
		if hasAlt {
			meta.Altitude = alt
			meta.HasAltitude = true
		}
	}
}
