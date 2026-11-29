package platform

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// QuickFolder represents a shortcut location (e.g. Pictures, C:\, Z:\).
type QuickFolder struct {
	Label string `json:"label"`
	Path  string `json:"path"`
	Kind  string `json:"kind"` // "shortcut" or "drive"
}

// SubDir represents a child directory inside a browsed folder.
type SubDir struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ListSubDirs lists non-hidden child folders of dir for the built-in folder browser.
func ListSubDirs(dir string) ([]SubDir, string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, "", err
	}
	var out []SubDir
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.EqualFold(name, "$RECYCLE.BIN") || strings.EqualFold(name, "System Volume Information") {
			continue
		}
		out = append(out, SubDir{
			Name: name,
			Path: filepath.Join(absDir, name),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	parent := filepath.Dir(absDir)
	if parent == absDir {
		parent = ""
	}
	return out, parent, nil
}
