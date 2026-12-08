package localengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/AoManoh/openace-mcp/internal/engine"
	"github.com/AoManoh/openace-mcp/internal/index"
	"github.com/AoManoh/openace-mcp/internal/workspace"
)

// 回收源目录已不存在的工作区索引子树。每个工作区目录对应缓存里的一个子树
// （<缓存>/<命名空间>/engines/local-hybrid/<目录名>-<路径哈希>/），worktree 删除
// 后子树不会自动消失，几份到十几份副本就是几 GB。判定只依赖本机可观察的事实：
// 源目录不存在、上一级目录存在（排除未挂载的盘、断开的网络盘）、本 daemon
// 没有在服务它、子树最后一次写入距今超过宽限期；删除前取得各配置子树的跨
// 进程写锁，另一个进程正在用时跳过。共享向量库不删：别的工作区可能复用其中
// 的向量，重新建同一内容时也不用再付费。

const (
	// workspaceSourceFile 写在子树根，记录规范化后的源目录；没有它时从
	// stat-snapshot.json 的 workspace 字段读取（Windows 上不写 stat 快照）。
	workspaceSourceFile = "workspace.json"
	// defaultOrphanIndexTTL 是未设置 OPENACE_ORPHAN_INDEX_TTL 时的宽限期；设为
	// off 只关闭自动删除，手动回收仍按这个宽限期判定。
	defaultOrphanIndexTTL = 24 * time.Hour
	orphanGCInterval      = time.Hour
	// orphanGCStartDelay 让 daemon 启动后先等会话重新连上、活动工作区登记
	// 完毕，再做第一次回收。
	orphanGCStartDelay = 10 * time.Minute
)

const (
	subtreeActive        = "active"
	subtreePresent       = "present"
	subtreeOrphanPending = "orphan-pending"
	subtreeOrphan        = "orphan"
	subtreeDeleted       = "deleted"
	subtreeUnknownSource = "unknown-source"
	subtreeParentMissing = "parent-missing"
	subtreeLocked        = "locked"
	subtreeDeleteFailed  = "delete-failed"
)

// subtreeWorkspaceRE 从 stat-snapshot.json 开头取 workspace 字段：该字段紧跟
// format 写在文件开头，不必解析整份快照（大仓的快照有几 MB）。
var subtreeWorkspaceRE = regexp.MustCompile(`"workspace"\s*:\s*("(?:[^"\\]|\\.)*")`)

// IndexSubtreesBase 返回当前缓存命名空间下 local-hybrid 子树所在的目录。
func IndexSubtreesBase() (string, error) {
	cache, err := workspace.CurrentCacheSnapshot()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache.Dir, cache.Namespace, "engines", EngineID), nil
}

// GCIndexSubtrees 实现 engine.IndexGCRunner：列出全部子树并回收判定为孤儿的
// 子树；dryRun 为真时只列出。
func (e *Engine) GCIndexSubtrees(ctx context.Context, dryRun bool) (engine.IndexGCReport, error) {
	base, err := IndexSubtreesBase()
	if err != nil {
		return engine.IndexGCReport{}, err
	}
	report, err := ScanIndexSubtrees(ctx, base, e.orphanTTL, e.activeWorkspaceKeys(), dryRun, time.Now())
	for _, sub := range report.Subtrees {
		if sub.Status == subtreeDeleted {
			e.logf("openace: removed index subtree %s (source %s no longer exists; last written %s; %d bytes reclaimed)",
				sub.Key, sub.Source, sub.LastModified.UTC().Format(time.RFC3339), sub.ReclaimableBytes)
		}
	}
	return report, err
}

// ScanIndexSubtrees 逐个检查 base 下的子树并给出判定；dryRun 为假时删除判定为
// orphan 的子树。ttl 不大于 0 表示配置关闭了自动删除，判定按默认宽限期。active
// 是本进程正在服务的子树（键为目录名）。不经 daemon 的 `openace-mcp daemon gc
// --dry-run` 也调用它（active 为空，只列出不删除）。
func ScanIndexSubtrees(ctx context.Context, base string, ttl time.Duration, active map[string]bool, dryRun bool, now time.Time) (engine.IndexGCReport, error) {
	report := engine.IndexGCReport{DryRun: dryRun, TTL: orphanTTLLabel(ttl), Subtrees: []engine.IndexSubtree{}}
	grace := ttl
	if grace <= 0 {
		grace = defaultOrphanIndexTTL
	}
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(base, entry.Name())
		info := inspectSubtree(dir)
		sub := engine.IndexSubtree{Key: entry.Name(), Source: info.source, Bytes: info.bytes,
			ReclaimableBytes: info.reclaimable, LastModified: info.lastModified}
		switch {
		case active[entry.Name()]:
			sub.Status = subtreeActive
		case info.source == "":
			sub.Status = subtreeUnknownSource
		default:
			sub.Status = classifySubtreeSource(info.source, info.lastModified, now, grace)
		}
		if sub.Status == subtreeOrphan && !dryRun {
			if err := deleteIndexSubtree(dir); err != nil {
				sub.Status, sub.Detail = subtreeDeleteFailed, err.Error()
				if errors.Is(err, index.ErrLockHeld) {
					sub.Status = subtreeLocked
				}
			} else {
				sub.Status = subtreeDeleted
				report.DeletedBytes += sub.ReclaimableBytes
			}
		}
		report.Subtrees = append(report.Subtrees, sub)
	}
	return report, nil
}

func orphanTTLLabel(ttl time.Duration) string {
	if ttl <= 0 {
		return "off"
	}
	return ttl.String()
}

// classifySubtreeSource 按源目录与其上一级是否存在、最后写入时刻给出判定。
// 读取源目录出错（不是“不存在”）时按存在处理，宁可不删。
func classifySubtreeSource(source string, lastModified time.Time, now time.Time, grace time.Duration) string {
	if _, err := os.Stat(source); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return subtreePresent
	}
	if _, err := os.Stat(filepath.Dir(source)); err != nil {
		return subtreeParentMissing
	}
	if now.Sub(lastModified) < grace {
		return subtreeOrphanPending
	}
	return subtreeOrphan
}

type subtreeInfo struct {
	source       string
	bytes        int64
	reclaimable  int64
	lastModified time.Time
}

// inspectSubtree 统计子树内文件的总大小、可回收大小（链接数为 1 的文件）与
// 最后写入时刻（不含 owner.lock），并读取源目录。
func inspectSubtree(dir string) subtreeInfo {
	info := subtreeInfo{source: readSubtreeSource(dir)}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		info.bytes += fi.Size()
		if fileLinkCount(fi) <= 1 {
			info.reclaimable += fi.Size()
		}
		// owner.lock 由持锁进程定时刷新，不代表索引内容的写入时刻；正在被
		// 占用的子树在删除前取锁时会被跳过（locked）。
		if d.Name() != "owner.lock" && fi.ModTime().After(info.lastModified) {
			info.lastModified = fi.ModTime()
		}
		return nil
	})
	return info
}

// readSubtreeSource 先读子树根的 workspace.json，再读各配置子树的
// stat-snapshot.json；都读不到或不是绝对路径时返回空。
func readSubtreeSource(dir string) string {
	if data, err := os.ReadFile(filepath.Join(dir, workspaceSourceFile)); err == nil {
		var v struct {
			Workspace string `json:"workspace"`
		}
		if json.Unmarshal(data, &v) == nil && filepath.IsAbs(v.Workspace) {
			return v.Workspace
		}
	}
	snapshots, _ := filepath.Glob(filepath.Join(dir, "*", workspace.StatSnapshotFile))
	for _, path := range snapshots {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		head := make([]byte, 64*1024)
		n, _ := io.ReadFull(f, head)
		f.Close()
		if m := subtreeWorkspaceRE.FindSubmatch(head[:n]); m != nil {
			if source, err := strconv.Unquote(string(m[1])); err == nil && filepath.IsAbs(source) {
				return source
			}
		}
	}
	return ""
}

// deleteIndexSubtree 先取得各配置子树的 owner.lock（任一被存活进程持有就放弃，
// 返回 index.ErrLockHeld），持锁删除整个子树，再释放锁。
func deleteIndexSubtree(dir string) error {
	profiles, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var locks []*index.ProcessLock
	defer func() {
		for _, lock := range locks {
			lock.Release()
		}
	}()
	for _, p := range profiles {
		if !p.IsDir() {
			continue
		}
		lock, err := index.AcquireLockAt(filepath.Join(dir, p.Name(), "owner.lock"), "orphan index gc")
		if err != nil {
			return fmt.Errorf("lock %s: %w", p.Name(), err)
		}
		locks = append(locks, lock)
	}
	return os.RemoveAll(dir)
}

// recordWorkspaceSource 在子树根写 workspace.json（已存在且一致时不写），供回收
// 判定读取源目录。写失败只记日志：它只影响回收，不影响检索。
func (e *Engine) recordWorkspaceSource(store *index.Store, canonical string) {
	dir := filepath.Dir(store.Root())
	path := filepath.Join(dir, workspaceSourceFile)
	if readSubtreeSource(dir) == canonical {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	data, _ := json.Marshal(map[string]string{"workspace": canonical})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		e.logf("openace: write %s: %v", path, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		e.logf("openace: write %s: %v", path, err)
	}
}

// activeWorkspaceKeys 返回本进程打开过 Store 或正在构建的子树，回收时跳过。
func (e *Engine) activeWorkspaceKeys() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	keys := make(map[string]bool, len(e.stores)+len(e.inflight))
	for key := range e.stores {
		keys[key] = true
	}
	for key := range e.inflight {
		keys[key] = true
	}
	return keys
}

// startOrphanGC 在配置了宽限期时启动后台回收：启动后等 orphanGCStartDelay，
// 之后每 orphanGCInterval 一次，Close 时停止。
func (e *Engine) startOrphanGC() {
	if e.orphanTTL <= 0 {
		return
	}
	go func() {
		timer := time.NewTimer(orphanGCStartDelay)
		defer timer.Stop()
		for {
			select {
			case <-e.gcStop:
				return
			case <-timer.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			if _, err := e.GCIndexSubtrees(ctx, false); err != nil {
				e.logf("openace: orphan index gc: %v", err)
			}
			cancel()
			timer.Reset(orphanGCInterval)
		}
	}()
}
