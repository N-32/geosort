//go:build windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	ole32                    = syscall.NewLazyDLL("ole32.dll")
	shell32                  = syscall.NewLazyDLL("shell32.dll")
	user32                   = syscall.NewLazyDLL("user32.dll")
	procCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	procCoUninitialize       = ole32.NewProc("CoUninitialize")
	procCoCreateInstance     = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
	procSHCreateItemFromPath = shell32.NewProc("SHCreateItemFromParsingName")
	procShellExecuteW        = shell32.NewProc("ShellExecuteW")
	procGetForegroundWindow  = user32.NewProc("GetForegroundWindow")
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// CLSID_FileOpenDialog = {DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}
var clsidFileOpenDialog = guid{
	Data1: 0xDC1C5A9C,
	Data2: 0xE88A,
	Data3: 0x4DDE,
	Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
}

// IID_IFileOpenDialog = {D57C7288-D4AD-4768-BE02-9D969532D960}
var iidIFileOpenDialog = guid{
	Data1: 0xD57C7288,
	Data2: 0xD4AD,
	Data3: 0x4768,
	Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
}

// IID_IShellItem = {43826D1E-E718-42EE-BC55-A1E261C37BFE}
var iidIShellItem = guid{
	Data1: 0x43826D1E,
	Data2: 0xE718,
	Data3: 0x42EE,
	Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
}

// iFileDialogVtbl matches IUnknown + IModalWindow + IFileDialog COM vtable slots.
type iFileDialogVtbl struct {
	QueryInterface      uintptr // 0
	AddRef              uintptr // 1
	Release             uintptr // 2
	Show                uintptr // 3
	SetFileTypes        uintptr // 4
	SetFileTypeIndex    uintptr // 5
	GetFileTypeIndex    uintptr // 6
	Advise              uintptr // 7
	Unadvise            uintptr // 8
	SetOptions          uintptr // 9
	GetOptions          uintptr // 10
	SetDefaultFolder    uintptr // 11
	SetFolder           uintptr // 12
	GetFolder           uintptr // 13
	GetCurrentSelection uintptr // 14
	SetFileName         uintptr // 15
	GetFileName         uintptr // 16
	SetTitle            uintptr // 17
	SetOkButtonLabel    uintptr // 18
	SetFileNameLabel    uintptr // 19
	GetResult           uintptr // 20
	AddPlace            uintptr // 21
	SetDefaultExtension uintptr // 22
	Close               uintptr // 23
	SetClientGuid       uintptr // 24
	ClearClientData     uintptr // 25
	SetFilter           uintptr // 26
}

type iFileDialog struct {
	vtbl *iFileDialogVtbl
}

type iShellItemVtbl struct {
	QueryInterface uintptr // 0
	AddRef         uintptr // 1
	Release        uintptr // 2
	BindToHandler  uintptr // 3
	GetParent      uintptr // 4
	GetDisplayName uintptr // 5
	GetAttributes  uintptr // 6
	Compare        uintptr // 7
}

type iShellItem struct {
	vtbl *iShellItemVtbl
}

// OpenAppURL launches the UI in a clean standalone Edge app window if Edge is available,
// falling back to ShellExecuteW with the user's default browser.
func OpenAppURL(url string) error {
	edgePaths := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("LocalAppData"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	for _, p := range edgePaths {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				cmd := exec.Command(p, "--app="+url, "--window-size=1400,880")
				if err := cmd.Start(); err == nil {
					return nil
				}
			}
		}
	}
	return shellOpen(url)
}

// PickFolder opens the native Windows Explorer folder picker (COM IFileOpenDialog with FOS_PICKFOLDERS)
// without spawning PowerShell or any external subprocess.
func PickFolder(title, initialDir string) (string, error) {
	if title == "" {
		title = "Select Folder"
	}

	type result struct {
		path string
		err  error
	}
	ch := make(chan result, 1)

	go func() {
		// COM modal dialogs must run on a locked STA OS thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		const coinitApartmentThreaded = 0x2
		const coinitDisableOLE1DDE = 0x4
		hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		if int32(hr) >= 0 {
			defer procCoUninitialize.Call()
		}

		path, err := pickFolderCOM(title, initialDir)
		ch <- result{path: path, err: err}
	}()

	res := <-ch
	return res.path, res.err
}

func pickFolderCOM(title, initialDir string) (string, error) {
	const clsctxInprocServer = 0x1
	var dlg *iFileDialog
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&dlg)),
	)
	if int32(hr) < 0 || dlg == nil || dlg.vtbl == nil {
		return "", errors.New("native_picker_unavailable")
	}
	defer syscall.SyscallN(dlg.vtbl.Release, uintptr(unsafe.Pointer(dlg)))

	// Configure FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_NOCHANGEDIR
	var opts uint32
	_, _, _ = syscall.SyscallN(dlg.vtbl.GetOptions, uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts)))
	const (
		fosNoChangeDir     = 0x00000008
		fosPickFolders     = 0x00000020
		fosForceFileSystem = 0x00000040
		fosPathMustExist   = 0x00000800
	)
	opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist | fosNoChangeDir
	_, _, _ = syscall.SyscallN(dlg.vtbl.SetOptions, uintptr(unsafe.Pointer(dlg)), uintptr(opts))

	if titlePtr, err := syscall.UTF16PtrFromString(title); err == nil {
		_, _, _ = syscall.SyscallN(dlg.vtbl.SetTitle, uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(titlePtr)))
	}

	if initialDir != "" {
		if info, err := os.Stat(initialDir); err == nil && info.IsDir() {
			if initPtr, err := syscall.UTF16PtrFromString(filepath.Clean(initialDir)); err == nil {
				var folderItem *iShellItem
				hrInit, _, _ := procSHCreateItemFromPath.Call(
					uintptr(unsafe.Pointer(initPtr)),
					0,
					uintptr(unsafe.Pointer(&iidIShellItem)),
					uintptr(unsafe.Pointer(&folderItem)),
				)
				if int32(hrInit) >= 0 && folderItem != nil && folderItem.vtbl != nil {
					_, _, _ = syscall.SyscallN(dlg.vtbl.SetFolder, uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(folderItem)))
					syscall.SyscallN(folderItem.vtbl.Release, uintptr(unsafe.Pointer(folderItem)))
				}
			}
		}
	}

	hwnd, _, _ := procGetForegroundWindow.Call()
	hrShow, _, _ := syscall.SyscallN(dlg.vtbl.Show, uintptr(unsafe.Pointer(dlg)), hwnd)
	const hresultCancelled = 0x800704C7
	if uint32(hrShow) == hresultCancelled {
		return "", errors.New("canceled")
	}
	if int32(hrShow) < 0 {
		return "", errors.New("native_picker_unavailable")
	}

	var item *iShellItem
	hrRes, _, _ := syscall.SyscallN(dlg.vtbl.GetResult, uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item)))
	if int32(hrRes) < 0 || item == nil || item.vtbl == nil {
		return "", errors.New("canceled")
	}
	defer syscall.SyscallN(item.vtbl.Release, uintptr(unsafe.Pointer(item)))

	const sigdnFileSysPath = 0x80058000
	var pathPtr *uint16
	hrName, _, _ := syscall.SyscallN(
		item.vtbl.GetDisplayName,
		uintptr(unsafe.Pointer(item)),
		uintptr(sigdnFileSysPath),
		uintptr(unsafe.Pointer(&pathPtr)),
	)
	if int32(hrName) < 0 || pathPtr == nil {
		return "", errors.New("failed to read selected folder path")
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pathPtr)))

	selected := strings.TrimSpace(utf16PtrToString(pathPtr))
	if selected == "" {
		return "", errors.New("canceled")
	}
	return selected, nil
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var units []uint16
	for i := 0; i < 32768; i++ {
		v := *(*uint16)(unsafe.Add(unsafe.Pointer(p), uintptr(i)*2))
		if v == 0 {
			break
		}
		units = append(units, v)
	}
	return syscall.UTF16ToString(units)
}

// RevealInExplorer opens Windows Explorer and selects the file (or opens the folder).
func RevealInExplorer(targetPath string) error {
	info, err := os.Stat(targetPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return shellOpen(targetPath)
	}
	return exec.Command("explorer.exe", "/select,"+targetPath).Start()
}

// OpenFile opens a photo, video, or URL with its default Windows application via ShellExecuteW
// (no cmd.exe subprocess).
func OpenFile(targetPath string) error {
	return shellOpen(targetPath)
}

func shellOpen(target string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	const swShowNormal = 1
	ret, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		swShowNormal,
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW failed (code %d)", ret)
	}
	return nil
}

// QuickFolders returns common Windows user folders and mounted drive letters (including OneDrive & Google Drive).
func QuickFolders() []QuickFolder {
	var out []QuickFolder
	home, _ := os.UserHomeDir()
	seen := make(map[string]bool)
	addIfExists := func(label, p, kind string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			seen[key] = true
			out = append(out, QuickFolder{Label: label, Path: clean, Kind: kind})
		}
	}

	if home != "" {
		addIfExists("Pictures", filepath.Join(home, "Pictures"), "shortcut")
		addIfExists("Desktop", filepath.Join(home, "Desktop"), "shortcut")
		addIfExists("Downloads", filepath.Join(home, "Downloads"), "shortcut")
		addIfExists("Documents", filepath.Join(home, "Documents"), "shortcut")
	}
	for _, envName := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if od := os.Getenv(envName); od != "" {
			addIfExists("OneDrive Pictures", filepath.Join(od, "Pictures"), "shortcut")
			addIfExists("OneDrive", od, "shortcut")
		}
	}

	for ch := 'C'; ch <= 'Z'; ch++ {
		drive := fmt.Sprintf("%c:\\", ch)
		if _, err := os.Stat(drive); err == nil {
			// Detect Google Drive for Desktop virtual drive (typically G:\My Drive)
			if myDrive := filepath.Join(drive, "My Drive"); func() bool {
				info, err := os.Stat(myDrive)
				return err == nil && info.IsDir()
			}() {
				addIfExists(fmt.Sprintf("Google Drive (%c:)", ch), myDrive, "shortcut")
			}
			addIfExists(fmt.Sprintf("Drive (%c:)", ch), drive, "drive")
		}
	}
	return out
}
