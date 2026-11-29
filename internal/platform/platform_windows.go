//go:build windows

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// OpenAppURL launches the UI in a clean standalone Edge app window if Edge is available,
// falling back to the user's default browser.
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
	// Fallback: default Windows browser
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	return cmd.Start()
}

// PickFolder opens a native Windows folder selection dialog in the foreground.
func PickFolder(title, initialDir string) (string, error) {
	if title == "" {
		title = "Select Folder"
	}
	// Escape single quotes for PowerShell single-quoted literals
	safeTitle := strings.ReplaceAll(title, "'", "''")
	safeInit := strings.ReplaceAll(initialDir, "'", "''")

	// Use System.Windows.Forms.FolderBrowserDialog with a topmost hidden owner form
	// so the dialog always opens in front of the browser/app window.
	script := fmt.Sprintf(`
Add-Type -AssemblyName System.Windows.Forms
[System.Windows.Forms.Application]::EnableVisualStyles()
$owner = New-Object System.Windows.Forms.Form
$owner.TopMost = $true
$owner.StartPosition = 'CenterScreen'
$owner.Opacity = 0
$owner.ShowInTaskbar = $false
$owner.Show()
$owner.Activate()
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = '%s'
$dlg.UseDescriptionForTitle = $true
$dlg.ShowNewFolderButton = $true
if ('%s' -ne '' -and (Test-Path -LiteralPath '%s')) {
    $dlg.SelectedPath = '%s'
}
$result = $dlg.ShowDialog($owner)
$owner.Close()
$owner.Dispose()
if ($result -eq [System.Windows.Forms.DialogResult]::OK) {
    [Console]::OutputEncoding = [System.Text.Encoding]::UTF8
    Write-Output $dlg.SelectedPath
}
`, safeTitle, safeInit, safeInit, safeInit)

	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("folder picker failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	selected := strings.TrimSpace(stdout.String())
	if selected == "" {
		return "", errors.New("canceled")
	}
	return selected, nil
}

// RevealInExplorer opens Windows Explorer and selects the file (or opens the folder).
func RevealInExplorer(targetPath string) error {
	info, err := os.Stat(targetPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return exec.Command("explorer.exe", targetPath).Start()
	}
	return exec.Command("explorer.exe", "/select,"+targetPath).Start()
}

// OpenFile opens a photo or video with its default Windows application.
func OpenFile(targetPath string) error {
	cmd := exec.Command("cmd.exe", "/c", "start", "", targetPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// QuickFolders returns common Windows user folders and mounted drive letters (including mapped shared drives).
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
