package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// FileTransfer records a single completed file copy or move for audit and Undo.
type FileTransfer struct {
	ItemID string `json:"itemId"`
	Src    string `json:"src"`
	Dst    string `json:"dst"`
	Action string `json:"action"` // "copy" or "move"
}

// BatchRecord stores an undoable batch of file operations.
type BatchRecord struct {
	ID          string         `json:"id"`
	Timestamp   time.Time      `json:"timestamp"`
	Action      string         `json:"action"` // "copy" or "move"
	DestRoot    string         `json:"destRoot"`
	Description string         `json:"description"`
	Transfers   []FileTransfer `json:"transfers"`
	CreatedDirs []string       `json:"createdDirs,omitempty"`
	Skipped     int            `json:"skipped"`
	Errors      []string       `json:"errors,omitempty"`
	Undone      bool           `json:"undone"`
}

// PlanItem describes one file to copy or move into a relative subfolder under DestRoot.
type PlanItem struct {
	ItemID    string
	SrcPath   string
	Subfolder string
}

// Manager performs safe copy/move batches and maintains persistent undo history.
type Manager struct {
	historyPath string
	mu          sync.Mutex
	history     []BatchRecord
}

// NewManager creates an operations manager with undo history stored at historyPath.
func NewManager(historyPath string) *Manager {
	m := &Manager{historyPath: historyPath}
	m.loadHistory()
	return m
}

// History returns recent batches (newest first).
func (m *Manager) History() []BatchRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]BatchRecord, len(m.history))
	for i := range m.history {
		out[i] = m.history[len(m.history)-1-i]
	}
	return out
}

// SanitizeRelFolder cleans a user-supplied relative subfolder path (supports nested paths like "2025/2025-07_Rome").
func SanitizeRelFolder(rel string) (string, error) {
	rel = strings.ReplaceAll(rel, "\\", "/")
	parts := strings.Split(rel, "/")
	var clean []string
	illegal := strings.NewReplacer(
		":", "-",
		"*", "",
		"?", "",
		"\"", "",
		"<", "",
		">", "",
		"|", "",
	)
	for _, p := range parts {
		p = strings.TrimSpace(illegal.Replace(p))
		p = strings.TrimRight(p, ". ")
		if p == "" || p == "." || p == ".." {
			continue
		}
		clean = append(clean, p)
	}
	if len(clean) == 0 {
		return "", errors.New("folder name cannot be empty")
	}
	return filepath.Join(clean...), nil
}

// Execute runs a copy or move batch safely with conflict handling ("rename" or "skip").
func (m *Manager) Execute(destRoot, action, conflictMode, description string, plan []PlanItem) (BatchRecord, error) {
	if action != "copy" && action != "move" {
		return BatchRecord{}, fmt.Errorf("invalid action %q (must be copy or move)", action)
	}
	if conflictMode != "skip" {
		conflictMode = "rename"
	}
	if strings.TrimSpace(destRoot) == "" {
		return BatchRecord{}, errors.New("destination base folder is required")
	}
	absDestRoot, err := filepath.Abs(destRoot)
	if err != nil {
		return BatchRecord{}, err
	}
	if err := os.MkdirAll(absDestRoot, 0o755); err != nil {
		return BatchRecord{}, fmt.Errorf("cannot create destination folder: %w", err)
	}

	batch := BatchRecord{
		ID:          fmt.Sprintf("batch-%d", time.Now().UnixNano()),
		Timestamp:   time.Now(),
		Action:      action,
		DestRoot:    absDestRoot,
		Description: description,
	}

	createdDirSet := make(map[string]bool)

	for _, item := range plan {
		relDir, err := SanitizeRelFolder(item.Subfolder)
		if err != nil {
			batch.Errors = append(batch.Errors, fmt.Sprintf("%s: %v", filepath.Base(item.SrcPath), err))
			continue
		}
		targetDir := filepath.Join(absDestRoot, relDir)
		// Track newly created directories so Undo can tidy empty folders
		if _, err := os.Stat(targetDir); os.IsNotExist(err) {
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				batch.Errors = append(batch.Errors, fmt.Sprintf("mkdir %s: %v", targetDir, err))
				continue
			}
			if !createdDirSet[targetDir] {
				createdDirSet[targetDir] = true
				batch.CreatedDirs = append(batch.CreatedDirs, targetDir)
			}
		}

		srcAbs, err := filepath.Abs(item.SrcPath)
		if err != nil {
			batch.Errors = append(batch.Errors, fmt.Sprintf("%s: %v", item.SrcPath, err))
			continue
		}

		dstPath := filepath.Join(targetDir, filepath.Base(srcAbs))
		// Skip if source and destination are the exact same path
		if samePath(srcAbs, dstPath) {
			batch.Skipped++
			continue
		}

		if _, err := os.Stat(dstPath); err == nil {
			if conflictMode == "skip" {
				batch.Skipped++
				continue
			}
			dstPath = uniquePath(dstPath)
		}

		if action == "copy" {
			if err := safeCopyFile(srcAbs, dstPath); err != nil {
				batch.Errors = append(batch.Errors, fmt.Sprintf("%s: %v", filepath.Base(srcAbs), err))
				continue
			}
		} else {
			if err := safeMoveFile(srcAbs, dstPath); err != nil {
				batch.Errors = append(batch.Errors, fmt.Sprintf("%s: %v", filepath.Base(srcAbs), err))
				continue
			}
		}

		batch.Transfers = append(batch.Transfers, FileTransfer{
			ItemID: item.ItemID,
			Src:    srcAbs,
			Dst:    dstPath,
			Action: action,
		})
	}

	if len(batch.Transfers) > 0 {
		m.mu.Lock()
		m.history = append(m.history, batch)
		if len(m.history) > 50 {
			m.history = m.history[len(m.history)-50:]
		}
		m.mu.Unlock()
		m.saveHistory()
	}

	return batch, nil
}

// Undo reverses a previously executed batch (moves moved files back, deletes copied files, cleans empty dirs).
func (m *Manager) Undo(batchID string) (BatchRecord, int, []string, error) {
	m.mu.Lock()
	idx := -1
	for i := range m.history {
		if m.history[i].ID == batchID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return BatchRecord{}, 0, nil, errors.New("batch not found")
	}
	if m.history[idx].Undone {
		m.mu.Unlock()
		return BatchRecord{}, 0, nil, errors.New("batch was already undone")
	}
	batch := m.history[idx]
	m.mu.Unlock()

	reverted := 0
	var errs []string

	// Process in reverse order
	for i := len(batch.Transfers) - 1; i >= 0; i-- {
		tr := batch.Transfers[i]
		if tr.Action == "move" {
			if err := os.MkdirAll(filepath.Dir(tr.Src), 0o755); err != nil {
				errs = append(errs, fmt.Sprintf("restore dir %s: %v", tr.Src, err))
				continue
			}
			dstTarget := tr.Src
			if _, err := os.Stat(dstTarget); err == nil {
				dstTarget = uniquePath(dstTarget)
			}
			if err := safeMoveFile(tr.Dst, dstTarget); err != nil {
				errs = append(errs, fmt.Sprintf("restore %s: %v", filepath.Base(tr.Dst), err))
				continue
			}
			reverted++
		} else {
			if err := os.Remove(tr.Dst); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Sprintf("remove copy %s: %v", filepath.Base(tr.Dst), err))
				continue
			}
			reverted++
		}
	}

	// Best-effort removal of empty directories created during the batch
	for i := len(batch.CreatedDirs) - 1; i >= 0; i-- {
		removeIfEmpty(batch.CreatedDirs[i], batch.DestRoot)
	}

	m.mu.Lock()
	m.history[idx].Undone = true
	updated := m.history[idx]
	m.mu.Unlock()
	m.saveHistory()

	return updated, reverted, errs, nil
}

func safeCopyFile(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmpPath := dst + ".geosort.tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}

	written, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()

	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	if written != srcInfo.Size() {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("size mismatch after copy (%d != %d)", written, srcInfo.Size())
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	// Preserve original modification timestamp
	_ = os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime())
	return nil
}

func safeMoveFile(src, dst string) error {
	// Fast atomic rename when on the same volume
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-drive or network share fallback: copy + verify + remove source
	if err := safeCopyFile(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

func uniquePath(path string) string {
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	for i := 1; i < 10000; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return fmt.Sprintf("%s_%d%s", base, time.Now().UnixNano(), ext)
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func removeIfEmpty(dir, stopAt string) {
	cleanStop := filepath.Clean(stopAt)
	cur := filepath.Clean(dir)
	for cur != "" && !samePath(cur, cleanStop) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(cur); err != nil {
			return
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return
		}
		cur = parent
	}
}

func (m *Manager) loadHistory() {
	if m.historyPath == "" {
		return
	}
	data, err := os.ReadFile(m.historyPath)
	if err != nil {
		return
	}
	var list []BatchRecord
	if err := json.Unmarshal(data, &list); err == nil {
		m.history = list
	}
}

func (m *Manager) saveHistory() {
	if m.historyPath == "" {
		return
	}
	m.mu.Lock()
	data, err := json.MarshalIndent(m.history, "", "  ")
	m.mu.Unlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.historyPath), 0o755)
	_ = os.WriteFile(m.historyPath, data, 0o644)
}
