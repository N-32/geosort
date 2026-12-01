// Command genrsrc generates Windows COFF resource object files
// (rsrc_windows_amd64.syso and rsrc_windows_arm64.syso) containing:
//   - Embedded multi-size GeoSort application icon (RT_ICON + RT_GROUP_ICON)
//   - Full VS_VERSIONINFO metadata (RT_VERSION)
//   - Windows Application Manifest with asInvoker UAC & PerMonitorV2 DPI (RT_MANIFEST)
//
// Zero external dependencies — uses only the Go standard library.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	rtIcon      = 3
	rtGroupIcon = 14
	rtVersion   = 16
	rtManifest  = 24

	langUSEnglish = 0x0409

	machineAMD64 = 0x8664
	machineARM64 = 0xAA64

	relocAMD64Addr32NB = 0x0003
	relocARM64Addr32NB = 0x0002
)

type resItem struct {
	typ  uint32
	id   uint32
	lang uint32
	data []byte
}

func main() {
	verFlag := flag.String("version", "", "Version string (defaults to reading VERSION file)")
	outDir := flag.String("out", ".", "Output directory for .syso files")
	flag.Parse()

	ver := strings.TrimSpace(*verFlag)
	if ver == "" {
		raw, err := os.ReadFile(filepath.Join(*outDir, "VERSION"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read VERSION: %v\n", err)
			os.Exit(1)
		}
		ver = strings.TrimSpace(string(raw))
	}
	ver = strings.TrimPrefix(ver, "v")
	major, minor, patch, build := parseVersion4(ver)
	ver4 := fmt.Sprintf("%d.%d.%d.%d", major, minor, patch, build)

	// 1. Render crisp anti-aliased GeoSort map-pin icon frames (PNG-in-ICO, supported since Vista)
	sizes := []int{16, 32, 48, 256}
	var items []resItem
	var grpBuf bytes.Buffer
	// GRPICONDIR header: idReserved(0), idType(1=icon), idCount(len(sizes))
	_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(len(sizes)))

	for i, sz := range sizes {
		pngBytes := renderPinIconPNG(sz)
		iconID := uint32(i + 1)
		items = append(items, resItem{
			typ:  rtIcon,
			id:   iconID,
			lang: langUSEnglish,
			data: pngBytes,
		})

		// GRPICONDIRENTRY (14 bytes)
		bDim := byte(sz)
		if sz >= 256 {
			bDim = 0 // 0 encodes 256 in ICO format
		}
		grpBuf.WriteByte(bDim)                                     // bWidth
		grpBuf.WriteByte(bDim)                                     // bHeight
		grpBuf.WriteByte(0)                                        // bColorCount
		grpBuf.WriteByte(0)                                        // bReserved
		_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(1))  // wPlanes
		_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(32)) // wBitCount
		_ = binary.Write(&grpBuf, binary.LittleEndian, uint32(len(pngBytes)))
		_ = binary.Write(&grpBuf, binary.LittleEndian, uint16(iconID))
	}
	items = append(items, resItem{
		typ:  rtGroupIcon,
		id:   1,
		lang: langUSEnglish,
		data: grpBuf.Bytes(),
	})

	// 2. Build full VS_VERSIONINFO resource
	verBytes := buildVersionInfo(major, minor, patch, build, ver, ver4)
	items = append(items, resItem{
		typ:  rtVersion,
		id:   1,
		lang: langUSEnglish,
		data: verBytes,
	})

	// 3. Build Windows Application Manifest
	manifest := buildManifest(ver4)
	items = append(items, resItem{
		typ:  rtManifest,
		id:   1,
		lang: langUSEnglish,
		data: []byte(manifest),
	})

	targets := []struct {
		name      string
		machine   uint16
		relocType uint16
	}{
		{"rsrc_windows_amd64.syso", machineAMD64, relocAMD64Addr32NB},
		{"rsrc_windows_arm64.syso", machineARM64, relocARM64Addr32NB},
	}

	for _, t := range targets {
		coff := buildCOFF(items, t.machine, t.relocType)
		dst := filepath.Join(*outDir, t.name)
		if err := os.WriteFile(dst, coff, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", dst, err)
			os.Exit(1)
		}
		fmt.Printf("Generated %s (v%s, %d bytes)\n", dst, ver, len(coff))
	}
}

func parseVersion4(s string) (uint16, uint16, uint16, uint16) {
	// Strip pre-release suffix if any (e.g. 0.4.0-rc1 -> 0.4.0)
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var nums [4]uint16
	for i := 0; i < len(parts) && i < 4; i++ {
		if v, err := strconv.Atoi(strings.TrimSpace(parts[i])); err == nil && v >= 0 && v <= 65535 {
			nums[i] = uint16(v)
		}
	}
	return nums[0], nums[1], nums[2], nums[3]
}

// renderPinIconPNG renders a crisp 4x supersampled GeoSort map-pin icon at size x size.
func renderPinIconPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	teal := [3]float64{30, 107, 92}        // #1E6B5C
	alabaster := [3]float64{246, 245, 241} // #F6F5F1
	terra := [3]float64{200, 90, 50}       // #C85A32

	// Pin geometry in normalized [-1, 1] space
	// Circle center at (0, -0.22), radius 0.56; teardrop point at (0, 0.86)
	const cx, cy, rad = 0.0, -0.22, 0.56
	const tipY = 0.86

	inPin := func(x, y float64) bool {
		dx := x - cx
		dy := y - cy
		if dx*dx+dy*dy <= rad*rad {
			return true
		}
		if y >= cy && y <= tipY {
			// Smooth tangent cone from circle down to rounded tip
			t := (y - cy) / (tipY - cy)
			// Tangent circle width tapers smoothly
			halfW := rad * math.Pow(1.0-t, 0.78)
			if math.Abs(dx) <= halfW {
				return true
			}
		}
		return false
	}

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var rSum, gSum, bSum, aSum float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					nx := ((float64(px)+(float64(sx)+0.5)/ss)/float64(size))*2.0 - 1.0
					ny := ((float64(py)+(float64(sy)+0.5)/ss)/float64(size))*2.0 - 1.0
					if !inPin(nx, ny) {
						continue
					}
					d := math.Hypot(nx-cx, ny-cy)
					var c [3]float64
					if d <= 0.11 {
						c = terra
					} else if d <= 0.27 {
						c = alabaster
					} else {
						c = teal
					}
					rSum += c[0]
					gSum += c[1]
					bSum += c[2]
					aSum += 1.0
				}
			}
			if aSum > 0 {
				alpha := aSum / float64(ss*ss)
				img.SetNRGBA(px, py, color.NRGBA{
					R: uint8(math.Round(rSum / aSum)),
					G: uint8(math.Round(gSum / aSum)),
					B: uint8(math.Round(bSum / aSum)),
					A: uint8(math.Round(alpha * 255)),
				})
			}
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func buildManifest(ver4 string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="%s" processorArchitecture="*" name="GeoSort" type="win32"/>
  <description>GeoSort - Photo Map and Folder Organizer</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
      <supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/>
      <supportedOS Id="{4a2f28e3-53b9-4441-ba9c-d69d4a4a6e38}"/>
      <supportedOS Id="{35138b9a-5d96-4fbd-8e2d-a2440225f93a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
    </windowsSettings>
  </application>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
</assembly>
`, ver4)
}

func buildVersionInfo(major, minor, patch, build uint16, verStr, ver4 string) []byte {
	// VS_FIXEDFILEINFO (52 bytes)
	var fixed bytes.Buffer
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0xFEEF04BD)) // dwSignature
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00010000)) // dwStrucVersion
	_ = binary.Write(&fixed, binary.LittleEndian, (uint32(major)<<16)|uint32(minor))
	_ = binary.Write(&fixed, binary.LittleEndian, (uint32(patch)<<16)|uint32(build))
	_ = binary.Write(&fixed, binary.LittleEndian, (uint32(major)<<16)|uint32(minor))
	_ = binary.Write(&fixed, binary.LittleEndian, (uint32(patch)<<16)|uint32(build))
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x0000003F)) // dwFileFlagsMask
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000000)) // dwFileFlags
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00040004)) // VOS_NT_WINDOWS32
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000001)) // VFT_APP
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0))          // dwFileSubtype
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0))          // dwFileDateMS
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0))          // dwFileDateLS

	kvPairs := [][2]string{
		{"Comments", "Open-source local photo map and folder organizer (https://github.com/N-32/geosort)"},
		{"CompanyName", "GeoSort Project"},
		{"FileDescription", "GeoSort - Photo Map and Folder Organizer"},
		{"FileVersion", ver4},
		{"InternalName", "geosort"},
		{"LegalCopyright", "Copyright (c) 2026 GeoSort Contributors"},
		{"OriginalFilename", "geosort.exe"},
		{"ProductName", "GeoSort"},
		{"ProductVersion", verStr},
	}

	var strEntries [][]byte
	for _, kv := range kvPairs {
		strEntries = append(strEntries, buildVersionStringNode(kv[0], kv[1]))
	}
	stringTable := buildVersionBlock("040904b0", 1, nil, 0, strEntries)
	stringFileInfo := buildVersionBlock("StringFileInfo", 1, nil, 0, [][]byte{stringTable})

	var transVal bytes.Buffer
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x0409)) // US English
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x04B0)) // Unicode (1200)
	varEntry := buildVersionBlock("Translation", 0, transVal.Bytes(), uint16(transVal.Len()), nil)
	varFileInfo := buildVersionBlock("VarFileInfo", 1, nil, 0, [][]byte{varEntry})

	return buildVersionBlock("VS_VERSION_INFO", 0, fixed.Bytes(), uint16(fixed.Len()), [][]byte{stringFileInfo, varFileInfo})
}

func buildVersionStringNode(key, val string) []byte {
	valUnits := utf16.Encode([]rune(val + "\x00"))
	var valBytes bytes.Buffer
	for _, u := range valUnits {
		_ = binary.Write(&valBytes, binary.LittleEndian, u)
	}
	// For String nodes, wValueLength is in UTF-16 words (including terminating NUL).
	return buildVersionBlock(key, 1, valBytes.Bytes(), uint16(len(valUnits)), nil)
}

func buildVersionBlock(key string, wType uint16, value []byte, wValueLength uint16, children [][]byte) []byte {
	var buf bytes.Buffer
	// Reserve 6-byte header: wLength, wValueLength, wType
	buf.Write(make([]byte, 6))
	writeUTF16Z(&buf, key)
	pad4(&buf)

	if len(value) > 0 {
		buf.Write(value)
	}
	for _, ch := range children {
		pad4(&buf)
		buf.Write(ch)
	}

	out := buf.Bytes()
	binary.LittleEndian.PutUint16(out[0:2], uint16(len(out)))
	binary.LittleEndian.PutUint16(out[2:4], wValueLength)
	binary.LittleEndian.PutUint16(out[4:6], wType)
	return out
}

func writeUTF16Z(buf *bytes.Buffer, s string) {
	for _, u := range utf16.Encode([]rune(s + "\x00")) {
		_ = binary.Write(buf, binary.LittleEndian, u)
	}
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

// buildCOFF packs resources into a valid Windows COFF .rsrc object file (.syso).
func buildCOFF(items []resItem, machine, relocType uint16) []byte {
	// Group items by typ -> id -> lang (all sorted ascending as required by Windows PE spec)
	typeMap := make(map[uint32]map[uint32][]resItem)
	for _, it := range items {
		if typeMap[it.typ] == nil {
			typeMap[it.typ] = make(map[uint32][]resItem)
		}
		typeMap[it.typ][it.id] = append(typeMap[it.typ][it.id], it)
	}

	var types []uint32
	for t := range typeMap {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool { return types[i] < types[j] })

	// Pre-compute directory sizes:
	// Level 1: 1 table (16 + 8*len(types))
	// Level 2: 1 table per type
	// Level 3: 1 table per (type, id)
	// Data entries: 16 bytes each
	// Payloads: 4-byte aligned raw bytes
	type idGroup struct {
		id    uint32
		items []resItem
	}
	type typeGroup struct {
		typ uint32
		ids []idGroup
	}
	var tree []typeGroup
	totalLeaves := 0
	for _, t := range types {
		var ids []uint32
		for id := range typeMap[t] {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		tg := typeGroup{typ: t}
		for _, id := range ids {
			list := typeMap[t][id]
			sort.Slice(list, func(i, j int) bool { return list[i].lang < list[j].lang })
			tg.ids = append(tg.ids, idGroup{id: id, items: list})
			totalLeaves += len(list)
		}
		tree = append(tree, tg)
	}

	// Calculate section offsets
	l1Size := 16 + 8*len(tree)
	l2Offsets := make([]int, len(tree))
	cursor := l1Size
	for i, tg := range tree {
		l2Offsets[i] = cursor
		cursor += 16 + 8*len(tg.ids)
	}
	l3Offsets := make([][]int, len(tree))
	for i, tg := range tree {
		l3Offsets[i] = make([]int, len(tg.ids))
		for j, ig := range tg.ids {
			l3Offsets[i][j] = cursor
			cursor += 16 + 8*len(ig.items)
		}
	}
	dataEntriesStart := cursor
	cursor += totalLeaves * 16

	// Build .rsrc section bytes + relocation offsets
	var rsrc bytes.Buffer
	writeDirHeader := func(numIDEntries uint16) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, numIDEntries)
	}

	// Level 1 (Types)
	writeDirHeader(uint16(len(tree)))
	for i, tg := range tree {
		_ = binary.Write(&rsrc, binary.LittleEndian, tg.typ)
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000|l2Offsets[i]))
	}

	// Level 2 (IDs)
	for i, tg := range tree {
		writeDirHeader(uint16(len(tg.ids)))
		for j, ig := range tg.ids {
			_ = binary.Write(&rsrc, binary.LittleEndian, ig.id)
			_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000|l3Offsets[i][j]))
		}
	}

	// Level 3 (Languages -> Data Entries)
	leafIdx := 0
	var flatLeaves []resItem
	for _, tg := range tree {
		for _, ig := range tg.ids {
			writeDirHeader(uint16(len(ig.items)))
			for _, it := range ig.items {
				entryOff := dataEntriesStart + leafIdx*16
				_ = binary.Write(&rsrc, binary.LittleEndian, it.lang)
				_ = binary.Write(&rsrc, binary.LittleEndian, uint32(entryOff))
				flatLeaves = append(flatLeaves, it)
				leafIdx++
			}
		}
	}

	// Compute payload offsets (4-byte aligned)
	payloadOffsets := make([]uint32, len(flatLeaves))
	pCur := cursor
	for i, it := range flatLeaves {
		for pCur%4 != 0 {
			pCur++
		}
		payloadOffsets[i] = uint32(pCur)
		pCur += len(it.data)
	}

	// Write IMAGE_RESOURCE_DATA_ENTRY records & record relocations for OffsetToData
	relocOffsets := make([]uint32, len(flatLeaves))
	for i, it := range flatLeaves {
		relocOffsets[i] = uint32(rsrc.Len())
		_ = binary.Write(&rsrc, binary.LittleEndian, payloadOffsets[i]) // Relocated RVA
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(it.data)))
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // CodePage
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Reserved
	}

	// Write payloads
	for _, it := range flatLeaves {
		pad4(&rsrc)
		rsrc.Write(it.data)
	}
	pad4(&rsrc)

	rsrcBytes := rsrc.Bytes()
	const coffHeaderSize = 20
	const secHeaderSize = 40
	rawDataOff := uint32(coffHeaderSize + secHeaderSize)
	relocOff := rawDataOff + uint32(len(rsrcBytes))
	symTableOff := relocOff + uint32(len(relocOffsets)*10)

	var out bytes.Buffer
	// COFF File Header (20 bytes)
	_ = binary.Write(&out, binary.LittleEndian, machine)
	_ = binary.Write(&out, binary.LittleEndian, uint16(1)) // NumberOfSections
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // TimeDateStamp
	_ = binary.Write(&out, binary.LittleEndian, symTableOff)
	_ = binary.Write(&out, binary.LittleEndian, uint32(1)) // NumberOfSymbols
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // SizeOfOptionalHeader
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Characteristics

	// Section Header ".rsrc" (40 bytes)
	out.Write([]byte(".rsrc\x00\x00\x00"))
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))              // VirtualSize
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))              // VirtualAddress
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(rsrcBytes))) // SizeOfRawData
	_ = binary.Write(&out, binary.LittleEndian, rawDataOff)             // PointerToRawData
	_ = binary.Write(&out, binary.LittleEndian, relocOff)               // PointerToRelocations
	_ = binary.Write(&out, binary.LittleEndian, uint32(0))              // PointerToLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(relocOffsets)))
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))          // NumberOfLinenumbers
	_ = binary.Write(&out, binary.LittleEndian, uint32(0x40000040)) // INITIALIZED_DATA | MEM_READ

	// Section raw data
	out.Write(rsrcBytes)

	// Relocations (10 bytes each)
	for _, off := range relocOffsets {
		_ = binary.Write(&out, binary.LittleEndian, off)       // VirtualAddress within .rsrc
		_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // SymbolTableIndex (0 = .rsrc)
		_ = binary.Write(&out, binary.LittleEndian, relocType)
	}

	// Symbol Table (18 bytes: symbol 0 = ".rsrc")
	out.Write([]byte(".rsrc\x00\x00\x00"))
	_ = binary.Write(&out, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&out, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0)) // Type
	out.WriteByte(3)                                       // IMAGE_SYM_CLASS_STATIC
	out.WriteByte(0)                                       // NumberOfAuxSymbols

	// Empty COFF String Table (4-byte size header = 4)
	_ = binary.Write(&out, binary.LittleEndian, uint32(4))

	return out.Bytes()
}
