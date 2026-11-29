//go:build windows

package thumbs

import (
	"errors"
	"image"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	ole32                           = syscall.NewLazyDLL("ole32.dll")
	shell32                         = syscall.NewLazyDLL("shell32.dll")
	gdi32                           = syscall.NewLazyDLL("gdi32.dll")
	procCoInitializeEx              = ole32.NewProc("CoInitializeEx")
	procSHCreateItemFromParsingName = shell32.NewProc("SHCreateItemFromParsingName")
	procGetObjectW                  = gdi32.NewProc("GetObjectW")
	procGetDIBits                   = gdi32.NewProc("GetDIBits")
	procCreateCompatibleDC          = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC                    = gdi32.NewProc("DeleteDC")
	procDeleteObject                = gdi32.NewProc("DeleteObject")
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// IID_IShellItemImageFactory = {BCC18B79-BA16-442F-80C4-8A59C30C463B}
var iidIShellItemImageFactory = guid{
	Data1: 0xBCC18B79,
	Data2: 0xBA16,
	Data3: 0x442F,
	Data4: [8]byte{0x80, 0xC4, 0x8A, 0x59, 0xC3, 0x0C, 0x46, 0x3B},
}

type bitmap struct {
	bmType       int32
	bmWidth      int32
	bmHeight     int32
	bmWidthBytes int32
	bmPlanes     uint16
	bmBitsPixel  uint16
	bmBits       uintptr
}

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type shellThumbReq struct {
	path   string
	maxDim int
	reply  chan shellThumbResp
}

type shellThumbResp struct {
	data []byte
	err  error
}

var (
	shellOnce sync.Once
	shellCh   chan shellThumbReq
)

func startShellWorker() {
	shellCh = make(chan shellThumbReq, 32)
	go func() {
		// Shell COM objects require an apartment-threaded OS thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		const coinitApartmentThreaded = 0x2
		_, _, _ = procCoInitializeEx.Call(0, coinitApartmentThreaded)

		for req := range shellCh {
			data, err := extractShellThumbnailSTA(req.path, req.maxDim)
			req.reply <- shellThumbResp{data: data, err: err}
		}
	}()
}

// nativeShellThumbnail extracts a thumbnail via Windows Shell (IShellItemImageFactory),
// supporting HEIC/HEIF, MP4, MOV, JPEG, PNG, and any codec installed on Windows.
func nativeShellThumbnail(path string, maxDim int) ([]byte, error) {
	shellOnce.Do(startShellWorker)
	reply := make(chan shellThumbResp, 1)
	shellCh <- shellThumbReq{path: path, maxDim: maxDim, reply: reply}
	res := <-reply
	return res.data, res.err
}

type iShellItemImageFactoryVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetImage       uintptr
}

type iShellItemImageFactory struct {
	vtbl *iShellItemImageFactoryVtbl
}

func extractShellThumbnailSTA(path string, maxDim int) ([]byte, error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}

	var factory *iShellItemImageFactory
	hr, _, _ := procSHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItemImageFactory)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if int32(hr) < 0 || factory == nil || factory.vtbl == nil {
		return nil, errors.New("SHCreateItemFromParsingName failed")
	}
	defer syscall.SyscallN(factory.vtbl.Release, uintptr(unsafe.Pointer(factory)))

	// Pack Win32 SIZE {cx, cy} into a single 64-bit register on amd64.
	sizePacked := uintptr(uint32(maxDim)) | (uintptr(uint32(maxDim)) << 32)
	const siigbfThumbnailOnly = 0x08
	const siigbfBiggerSizeOk = 0x01

	var hbmp uintptr
	hr, _, _ = syscall.SyscallN(
		factory.vtbl.GetImage,
		uintptr(unsafe.Pointer(factory)),
		sizePacked,
		uintptr(siigbfThumbnailOnly|siigbfBiggerSizeOk),
		uintptr(unsafe.Pointer(&hbmp)),
	)
	if int32(hr) < 0 || hbmp == 0 {
		return nil, errors.New("IShellItemImageFactory::GetImage failed")
	}
	defer procDeleteObject.Call(hbmp)

	var bm bitmap
	ret, _, _ := procGetObjectW.Call(hbmp, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm)))
	if ret == 0 || bm.bmWidth <= 0 || bm.bmHeight <= 0 {
		return nil, errors.New("GetObjectW failed")
	}
	w, h := int(bm.bmWidth), int(bm.bmHeight)
	if w > 4096 || h > 4096 {
		return nil, errors.New("thumbnail dimensions too large")
	}

	hdc, _, _ := procCreateCompatibleDC.Call(0)
	if hdc == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdc)

	var bih bitmapInfoHeader
	bih.biSize = uint32(unsafe.Sizeof(bih))
	bih.biWidth = int32(w)
	bih.biHeight = -int32(h) // negative height = top-down DIB
	bih.biPlanes = 1
	bih.biBitCount = 32
	bih.biCompression = 0 // BI_RGB

	pixels := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(
		hdc,
		hbmp,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&pixels[0])),
		uintptr(unsafe.Pointer(&bih)),
		0, // DIB_RGB_COLORS
	)
	if lines == 0 {
		return nil, errors.New("GetDIBits failed")
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Convert BGRA -> RGBA
	for i := 0; i < len(pixels); i += 4 {
		img.Pix[i+0] = pixels[i+2]
		img.Pix[i+1] = pixels[i+1]
		img.Pix[i+2] = pixels[i+0]
		img.Pix[i+3] = 255
	}

	resized := resizeBilinear(img, maxDim)
	return encodeJPEG(resized, 82)
}
