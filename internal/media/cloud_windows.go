//go:build windows

package media

import (
	"context"
	"io"
	"os"
	"syscall"
	"unsafe"
)

const (
	fileAttrSparseFile         = 0x00000200
	fileAttrReparsePoint       = 0x00000400
	fileAttrOffline            = 0x00001000
	fileAttrRecallOnOpen       = 0x00040000
	fileAttrPinned             = 0x00080000
	fileAttrUnpinned           = 0x00100000
	fileAttrRecallOnDataAccess = 0x00400000
	invalidFileAttributes      = 0xFFFFFFFF
)

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procGetCompressedFileSizeW = kernel32.NewProc("GetCompressedFileSizeW")
)

// detectCloudStatus inspects Windows NTFS/Cloud-Filter attributes WITHOUT opening
// the file or triggering a OneDrive / Google Drive download.
// Returns (cloudOnly, cloudState) where cloudState is "cloud", "pinned", or "local".
func detectCloudStatus(path string, logicalSize int64) (bool, string) {
	if testCloudDetector != nil {
		return testCloudDetector(path, logicalSize)
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false, "local"
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil || attrs == invalidFileAttributes {
		return false, "local"
	}

	// Primary cloud placeholder flags:
	// - FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS: OneDrive Files On-Demand, CfApi, iCloud Drive, Google Drive folder-stream
	// - FILE_ATTRIBUTE_RECALL_ON_OPEN: cloud placeholder recalled on open
	// - FILE_ATTRIBUTE_OFFLINE: Google Drive for Desktop streamed files & legacy cloud placeholders
	if (attrs & (fileAttrRecallOnDataAccess | fileAttrRecallOnOpen | fileAttrOffline)) != 0 {
		return true, "cloud"
	}

	// Secondary check: sparse reparse point with 0 bytes allocated on disk while logical size > 0
	if logicalSize > 0 && (attrs&fileAttrReparsePoint) != 0 && (attrs&fileAttrSparseFile) != 0 {
		if allocBytes, ok := getAllocatedDiskSize(p); ok && allocBytes == 0 {
			return true, "cloud"
		}
	}

	if (attrs & fileAttrPinned) != 0 {
		return false, "pinned"
	}
	return false, "local"
}

func getAllocatedDiskSize(pathPtr *uint16) (uint64, bool) {
	var high uint32
	low, _, err := procGetCompressedFileSizeW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&high)),
	)
	if uint32(low) == 0xFFFFFFFF && err != nil && err != syscall.Errno(0) {
		return 0, false
	}
	return (uint64(high) << 32) | uint64(uint32(low)), true
}

// hydrateFile forces Windows OneDrive / Google Drive for Desktop to download and cache
// a cloud-only file locally by streaming its bytes to EOF, respecting context cancellation.
func hydrateFile(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, rerr := f.Read(buf)
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}
