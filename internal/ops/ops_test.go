package ops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyMoveConflictAndUndo(t *testing.T) {
	srcDir := t.TempDir()
	destDir := t.TempDir()
	histPath := filepath.Join(t.TempDir(), "history.json")
	mgr := NewManager(histPath)

	srcA := filepath.Join(srcDir, "IMG_001.jpg")
	srcB := filepath.Join(srcDir, "IMG_002.jpg")
	if err := os.WriteFile(srcA, []byte("photo-A-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcB, []byte("photo-B-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Copy batch
	batch1, err := mgr.Execute(destDir, "copy", "rename", "Copy test", []PlanItem{
		{ItemID: "a", SrcPath: srcA, Subfolder: "2025/Paris"},
	})
	if err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	if len(batch1.Transfers) != 1 {
		t.Fatalf("expected 1 transfer, got %d", len(batch1.Transfers))
	}
	copiedPath := batch1.Transfers[0].Dst
	if _, err := os.Stat(copiedPath); err != nil {
		t.Fatalf("copied file missing: %v", err)
	}
	// Source still exists
	if _, err := os.Stat(srcA); err != nil {
		t.Fatalf("source should still exist after copy")
	}

	// 2. Copy same file again -> auto-rename conflict resolution
	batch2, err := mgr.Execute(destDir, "copy", "rename", "Copy conflict", []PlanItem{
		{ItemID: "a", SrcPath: srcA, Subfolder: "2025/Paris"},
	})
	if err != nil {
		t.Fatalf("second copy failed: %v", err)
	}
	if filepath.Base(batch2.Transfers[0].Dst) != "IMG_001 (1).jpg" {
		t.Fatalf("expected auto-renamed file, got %s", batch2.Transfers[0].Dst)
	}

	// 3. Undo second copy
	_, reverted, errs, err := mgr.Undo(batch2.ID)
	if err != nil || len(errs) > 0 || reverted != 1 {
		t.Fatalf("undo copy failed: reverted=%d errs=%v err=%v", reverted, errs, err)
	}
	if _, err := os.Stat(batch2.Transfers[0].Dst); !os.IsNotExist(err) {
		t.Fatalf("expected undone copy to be removed")
	}

	// 4. Move batch + Undo move
	batch3, err := mgr.Execute(destDir, "move", "rename", "Move test", []PlanItem{
		{ItemID: "b", SrcPath: srcB, Subfolder: "Rome"},
	})
	if err != nil {
		t.Fatalf("move failed: %v", err)
	}
	if _, err := os.Stat(srcB); !os.IsNotExist(err) {
		t.Fatalf("source should be removed after move")
	}
	if _, err := os.Stat(batch3.Transfers[0].Dst); err != nil {
		t.Fatalf("moved file missing at destination")
	}

	_, reverted, errs, err = mgr.Undo(batch3.ID)
	if err != nil || len(errs) > 0 || reverted != 1 {
		t.Fatalf("undo move failed: reverted=%d errs=%v err=%v", reverted, errs, err)
	}
	if _, err := os.Stat(srcB); err != nil {
		t.Fatalf("source should be restored after undo move")
	}
	if _, err := os.Stat(filepath.Join(destDir, "Rome")); !os.IsNotExist(err) {
		t.Fatalf("expected empty created directory to be cleaned up on undo")
	}
}
