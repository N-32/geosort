//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// OpenAppURL opens the app URL in the default browser on Linux/macOS.
func OpenAppURL(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

// PickFolder attempts zenity/osascript on non-Windows, otherwise instructs the UI to open its built-in browser.
func PickFolder(title, initialDir string) (string, error) {
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("osascript", "-e", `POSIX path of (choose folder with prompt "`+title+`")`).Output()
		if err != nil {
			return "", errors.New("canceled")
		}
		return filepath.Clean(string(out)), nil
	}
	if zenity, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.Command(zenity, "--file-selection", "--directory", "--title="+title).Output()
		if err != nil {
			return "", errors.New("canceled")
		}
		return filepath.Clean(string(out)), nil
	}
	return "", errors.New("native_picker_unavailable")
}

// RevealInExplorer opens the system file manager at targetPath.
func RevealInExplorer(targetPath string) error {
	dir := targetPath
	if info, err := os.Stat(targetPath); err == nil && !info.IsDir() {
		dir = filepath.Dir(targetPath)
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", "-R", targetPath).Start()
	default:
		return exec.Command("xdg-open", dir).Start()
	}
}

// OpenFile opens a file with the system default handler.
func OpenFile(targetPath string) error {
	return OpenAppURL(targetPath)
}

// QuickFolders returns standard user folders on Linux/macOS.
func QuickFolders() []QuickFolder {
	var out []QuickFolder
	home, _ := os.UserHomeDir()
	addIfExists := func(label, p, kind string) {
		if p == "" {
			return
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			out = append(out, QuickFolder{Label: label, Path: p, Kind: kind})
		}
	}
	if home != "" {
		addIfExists("Home", home, "shortcut")
		addIfExists("Pictures", filepath.Join(home, "Pictures"), "shortcut")
		addIfExists("Desktop", filepath.Join(home, "Desktop"), "shortcut")
		addIfExists("Downloads", filepath.Join(home, "Downloads"), "shortcut")
	}
	addIfExists("Root (/)", "/", "drive")
	return out
}
