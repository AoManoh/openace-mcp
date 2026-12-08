package localengine

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AoManoh/openace-mcp/internal/index"
	"github.com/AoManoh/openace-mcp/internal/pathutil"
)

// git worktree 的首次构建从主仓库已发布的 revision 起步：把主仓库 manifest 引用的
// 分段逐文件硬链接进 worktree 的子树，以主仓库 manifest 为底稿发布 worktree 的
// 第一个 revision（工作区身份换成 worktree），随后走现有的增量构建，按内容哈希
// 对比 worktree 的实际文件，只为差异文件写删除标记与增量分段。分段写成后不再
// 修改（向量文件 O_EXCL 一次写成、只读映射；词法分段只读打开），硬链接给两个
// 子树用不会互相改写。硬链接失败（跨文件系统、Windows）时逐文件复制，结果相同，
// 只是不省磁盘。起步任一步失败都放弃起步，按原来的全量构建，不影响正确性。

// gitMainWorktree 判断 root 是否是某个仓库的附加 worktree：root/.git 是文件，内容
// 为 "gitdir: <主仓库>/.git/worktrees/<名字>"。返回主仓库根目录。
func gitMainWorktree(root string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(root, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	worktrees := filepath.Dir(gitdir)
	if filepath.Base(worktrees) != "worktrees" || filepath.Base(filepath.Dir(worktrees)) != ".git" {
		return "", false
	}
	main := filepath.Dir(filepath.Dir(worktrees))
	if info, err := os.Stat(main); err != nil || !info.IsDir() || filepath.Clean(main) == filepath.Clean(root) {
		return "", false
	}
	return main, true
}

// seedFromMainWorktree 在 worktree 子树还没有 revision 时尝试从主仓库起步，调用方
// 已持有 store 的写锁。成功返回发布的底稿 manifest；不适用或失败返回 nil（失败
// 记日志），调用方按全量构建继续。
func (e *Engine) seedFromMainWorktree(root pathutil.WorkspaceRoot, store *index.Store) *index.Manifest {
	if !e.worktreeSeed {
		return nil
	}
	mainDir, ok := gitMainWorktree(root.CanonicalPath)
	if !ok {
		return nil
	}
	_, mainKey, err := e.resolveRoot(mainDir)
	if err != nil {
		return nil
	}
	profileRoot := store.Root()
	mainStore, err := index.OpenExistingStore(filepath.Join(filepath.Dir(filepath.Dir(profileRoot)), mainKey, filepath.Base(profileRoot)))
	if err != nil {
		return nil
	}
	mainManifest, _, err := mainStore.ResolveUsable()
	if err != nil || mainManifest == nil {
		return nil
	}
	seed, err := cloneManifest(mainManifest)
	if err != nil {
		e.logf("openace: worktree seed %s: %v", root.CanonicalPath, err)
		return nil
	}
	linked, copied := 0, 0
	for _, segment := range seed.Segments {
		dst := store.SegmentPathFor(segment.ID)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		tmp := dst + ".seed-tmp"
		_ = os.RemoveAll(tmp)
		l, c, err := linkOrCopyTree(mainStore.SegmentPathFor(segment.ID), tmp)
		if err == nil {
			err = os.Rename(tmp, dst)
		}
		if err != nil {
			_ = os.RemoveAll(tmp)
			e.logf("openace: worktree seed %s: segment %s: %v; falling back to a full build", root.CanonicalPath, segment.ID, err)
			return nil
		}
		linked, copied = linked+l, copied+c
	}
	now := time.Now().UTC()
	seed.Workspace = index.WorkspaceIdentity{CanonicalPath: root.CanonicalPath, PathKind: string(root.PathKind), HostOS: root.HostOS}
	seed.Revision = "rev-" + index.NewBuildID()
	seed.PreviousRevision = ""
	seed.CreatedAt, seed.ActivatedAt = now, now
	if err := store.VerifyManifest(seed); err != nil {
		e.logf("openace: worktree seed %s: verify: %v; falling back to a full build", root.CanonicalPath, err)
		return nil
	}
	if err := store.Publish(seed, ""); err != nil {
		e.logf("openace: worktree seed %s: publish: %v; falling back to a full build", root.CanonicalPath, err)
		return nil
	}
	e.logf("openace: seeded worktree index %s from %s revision %s (%d segments, %d files linked, %d copied)",
		root.CanonicalPath, mainDir, mainManifest.Revision, len(seed.Segments), linked, copied)
	return seed
}

// cloneManifest 经 JSON 往返深拷贝 manifest，底稿的修改不影响主仓库的句柄。
func cloneManifest(m *index.Manifest) (*index.Manifest, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out index.Manifest
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	out.Normalize()
	return &out, nil
}

// linkOrCopyTree 把 src 目录树逐文件硬链接到 dst，硬链接失败的文件改为复制。
// 返回链接与复制的文件数。
func linkOrCopyTree(src, dst string) (linked, copied int, err error) {
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if err := os.Link(path, target); err == nil {
			linked++
			return nil
		}
		if err := copyFile(path, target); err != nil {
			return fmt.Errorf("copy %s: %w", rel, err)
		}
		copied++
		return nil
	})
	return linked, copied, err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
