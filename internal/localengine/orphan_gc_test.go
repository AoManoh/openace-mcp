package localengine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/AoManoh/openace-mcp/internal/index"
	"github.com/AoManoh/openace-mcp/internal/workspace"
)

// makeSubtree 在 base 下建一个子树：<key>/<配置>/segments/s1/data（size 字节），
// source 非空时按 viaSnapshot 写进 workspace.json 或 stat-snapshot.json，最后把
// 子树内所有文件的修改时刻设为 mtime。
func makeSubtree(t *testing.T, base, key, source string, viaSnapshot bool, size int, mtime time.Time) string {
	t.Helper()
	dir := filepath.Join(base, key)
	profile := filepath.Join(dir, "default-v9+lex-bm25")
	if err := os.MkdirAll(filepath.Join(profile, "segments", "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "segments", "s1", "data"), make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if source != "" {
		path, body := filepath.Join(dir, workspaceSourceFile), map[string]any{"workspace": source}
		if viaSnapshot {
			path, body = filepath.Join(profile, workspace.StatSnapshotFile), map[string]any{"format": 1, "workspace": source, "entries": []any{}}
		}
		data, _ := json.Marshal(body)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			_ = os.Chtimes(p, mtime, mtime)
		}
		return nil
	})
	return dir
}

// TestScanIndexSubtreesClassifiesAndDeletes：源目录在的子树保留；源目录不在、上一级
// 在、超过宽限期的子树判为 orphan，dry-run 只列出，否则删除；未过宽限期的判为
// orphan-pending；上一级也不在的判为 parent-missing；读不到源目录的判为
// unknown-source；本进程正在服务的判为 active；写锁被存活进程持有的跳过并判为
// locked。可回收大小不计硬链接到别处的文件。
func TestScanIndexSubtreesClassifiesAndDeletes(t *testing.T) {
	base, src := t.TempDir(), t.TempDir()
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	present := filepath.Join(src, "present")
	if err := os.MkdirAll(present, 0o755); err != nil {
		t.Fatal(err)
	}
	presentDir := makeSubtree(t, base, "present-1", present, false, 100, old)
	orphanDir := makeSubtree(t, base, "orphan-1", filepath.Join(src, "gone"), false, 300, old)
	makeSubtree(t, base, "pending-1", filepath.Join(src, "gone2"), true, 100, now)
	makeSubtree(t, base, "parent-1", filepath.Join(src, "nope", "gone"), false, 100, old)
	makeSubtree(t, base, "unknown-1", "", false, 100, old)
	makeSubtree(t, base, "active-1", filepath.Join(src, "gone3"), false, 100, old)
	lockedDir := makeSubtree(t, base, "locked-1", filepath.Join(src, "gone4"), true, 100, old)
	hold, err := index.AcquireLockAt(filepath.Join(lockedDir, "default-v9+lex-bm25", "owner.lock"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	linkedSize := int64(0)
	if runtime.GOOS != "windows" {
		shared := filepath.Join(orphanDir, "default-v9+lex-bm25", "segments", "s1", "data")
		if err := os.Link(shared, filepath.Join(presentDir, "default-v9+lex-bm25", "segments", "s1", "linked")); err != nil {
			t.Fatal(err)
		}
		linkedSize = 300
	}

	report, err := ScanIndexSubtrees(context.Background(), base, 24*time.Hour, map[string]bool{"active-1": true}, true, now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"present-1": subtreePresent, "orphan-1": subtreeOrphan, "pending-1": subtreeOrphanPending,
		"parent-1": subtreeParentMissing, "unknown-1": subtreeUnknownSource, "active-1": subtreeActive, "locked-1": subtreeOrphan}
	got := map[string]string{}
	var orphanReclaimable int64
	for _, sub := range report.Subtrees {
		got[sub.Key] = sub.Status
		if sub.Key == "orphan-1" {
			orphanReclaimable = sub.ReclaimableBytes
		}
	}
	for key, status := range want {
		if got[key] != status {
			t.Fatalf("%s 应判为 %s，实际 %s（全部 %v）", key, status, got[key], got)
		}
	}
	if !report.DryRun || report.TTL != "24h0m0s" || orphanReclaimable < 300-linkedSize || orphanReclaimable > 400-linkedSize {
		t.Fatalf("dry-run 报告不对: dry=%v ttl=%s reclaimable=%d linked=%d", report.DryRun, report.TTL, orphanReclaimable, linkedSize)
	}
	if _, err := os.Stat(orphanDir); err != nil {
		t.Fatalf("dry-run 不应删除: %v", err)
	}

	report, err = ScanIndexSubtrees(context.Background(), base, 24*time.Hour, map[string]bool{"active-1": true}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range report.Subtrees {
		got[sub.Key] = sub.Status
	}
	if got["orphan-1"] != subtreeDeleted || got["locked-1"] != subtreeLocked || report.DeletedBytes != orphanReclaimable {
		t.Fatalf("回收结果不对: %v deleted=%d", got, report.DeletedBytes)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("orphan 子树应已删除: %v", err)
	}
	for _, keep := range []string{presentDir, lockedDir, filepath.Join(base, "pending-1"), filepath.Join(base, "parent-1"), filepath.Join(base, "unknown-1"), filepath.Join(base, "active-1")} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("不该删除 %s: %v", keep, err)
		}
	}
}

// TestParseOrphanIndexTTL：未设置为 24 小时，off 与 0 关闭自动删除，负值报错。
func TestParseOrphanIndexTTL(t *testing.T) {
	cases := map[string]time.Duration{"": 24 * time.Hour, "off": 0, "OFF": 0, "0": 0, "2h": 2 * time.Hour}
	for raw, want := range cases {
		t.Setenv(EnvOrphanIndexTTL, raw)
		got, err := parseOrphanIndexTTL()
		if err != nil || got != want {
			t.Fatalf("%q 应解析为 %v，实际 %v err=%v", raw, want, got, err)
		}
	}
	t.Setenv(EnvOrphanIndexTTL, "-1h")
	if _, err := parseOrphanIndexTTL(); err == nil {
		t.Fatal("负值应报错")
	}
}
