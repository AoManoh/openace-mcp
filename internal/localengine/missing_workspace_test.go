package localengine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AoManoh/openace-mcp/internal/engine"
)

// isMissingWorkspaceError 判断 err 是否为“目录不存在”的请求类错误（daemon 据此返回 400）。
func isMissingWorkspaceError(err error) bool {
	return err != nil && engine.IsInvalidRequest(err) && strings.Contains(err.Error(), "workspace directory does not exist")
}

// assertNoSubtree 断言没有为 dir 建索引子树，也没有把它记为正在使用的子树。
func assertNoSubtree(t *testing.T, e *Engine, dir string) {
	t.Helper()
	_, key, err := e.resolveRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	base, err := IndexSubtreesBase()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, key)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("不应为 %s 建索引子树 %s: %v", dir, key, err)
	}
	if e.activeWorkspaceKeys()[key] {
		t.Fatalf("不应把 %s 记为正在使用的子树", key)
	}
}

// 不存在、引擎也没有任何状态的目录：只读的 workspace_status 与 repo_map 按请求类
// 错误返回，并且不在缓存里建子树。改动前两者都经 storeFor 建出空子树
// （manifests、segments、staging 三个空目录），workspace_status 返回 idle，
// repo_map 提示先去同步，调用方看不出路径写错；空子树没有 workspace.json，
// 回收也删不掉。
func TestMissingWorkspaceRejectedWithoutCreatingSubtree(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	ref := engine.WorkspaceRef{DirectoryPath: missing}

	if _, err := e.WorkspaceStatus(ctx, ref); !isMissingWorkspaceError(err) {
		t.Fatalf("workspace_status 对不存在的目录应返回目录不存在的请求类错误: %v", err)
	}
	if _, err := e.RepoMap(ctx, engine.RepoMapRequest{Workspace: ref}); !isMissingWorkspaceError(err) {
		t.Fatalf("repo_map 对不存在的目录应返回目录不存在的请求类错误: %v", err)
	}
	assertNoSubtree(t, e, missing)
}

// 存在但还没有建过索引的目录：workspace_status 照旧返回 idle，repo_map 照旧返回
// index_not_ready；两者都不为它建子树，第一次同步时再建。
func TestUnindexedWorkspaceStatusIdleWithoutCreatingSubtree(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	dir := t.TempDir()
	ref := engine.WorkspaceRef{DirectoryPath: dir}

	status, err := e.WorkspaceStatus(ctx, ref)
	if err != nil || status.Stage != engine.IndexStageIdle {
		t.Fatalf("没有索引的目录应返回 idle: stage=%s err=%v", status.Stage, err)
	}
	if _, err := e.RepoMap(ctx, engine.RepoMapRequest{Workspace: ref}); err == nil || engine.IsInvalidRequest(err) || !strings.Contains(err.Error(), "index_not_ready") {
		t.Fatalf("没有索引的目录 repo_map 应返回 index_not_ready: %v", err)
	}
	assertNoSubtree(t, e, dir)
}

// 源目录删除后引擎重启（模拟 daemon 重启，内存里没有跟踪器）：磁盘上还有可用
// revision，workspace_status 与 repo_map 仍按该 revision 作答。pathutil 的契约
// 写明 daemon 对已删除工作区查询状态依赖不存在路径的词法规范化。
func TestDeletedWorkspaceStillReportedAfterRestart(t *testing.T) {
	t.Setenv("OPENACE_CACHE_DIR", t.TempDir())
	t.Setenv("OPENACE_CACHE_NAMESPACE", "test")
	ctx := context.Background()
	root := newFixtureWorkspace(t)
	first, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	synced, err := first.Sync(ctx, syncRequest(root))
	if err != nil {
		t.Fatalf("首次 sync: %v", err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	second, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	ref := engine.WorkspaceRef{DirectoryPath: root}
	status, err := second.WorkspaceStatus(ctx, ref)
	if err != nil || status.Stage != engine.IndexStageReady || status.IndexRevision != synced.IndexRevision {
		t.Fatalf("已删除工作区应按磁盘上的 revision 返回状态: stage=%s revision=%s want=%s err=%v", status.Stage, status.IndexRevision, synced.IndexRevision, err)
	}
	if _, err := second.RepoMap(ctx, engine.RepoMapRequest{Workspace: ref}); err != nil {
		t.Fatalf("已删除工作区的 repo_map 应按磁盘上的 revision 作答: %v", err)
	}
}

// 维度待定期间（deferredEngine）：不存在的目录同样按目录不存在的请求类错误返回，
// 与 pendingError 注释写明的规则一致；改动前 workspace_status 返回 idle，检索
// 返回维度待定的错误。
func TestDeferredEngineRejectsMissingWorkspace(t *testing.T) {
	t.Setenv("OPENACE_CACHE_DIR", t.TempDir())
	server := newEmbedServer(t, 8)
	server.setFailWhen(func([]string) bool { return true })
	service, err := newService(autoDimensionOptions(server.ts.URL), t.Logf, serviceTiming{startupProbe: time.Second, retryWait: waitFor(time.Hour)})
	if err != nil {
		t.Fatalf("维度探测失败时服务应照常构造: %v", err)
	}
	t.Cleanup(func() { closeService(t, service) })
	ref := engine.WorkspaceRef{DirectoryPath: filepath.Join(t.TempDir(), "does-not-exist")}
	ctx := context.Background()

	if _, err := service.(engine.WorkspaceInspector).WorkspaceStatus(ctx, ref); !isMissingWorkspaceError(err) {
		t.Fatalf("维度待定时 workspace_status 对不存在的目录应返回目录不存在的请求类错误: %v", err)
	}
	if _, err := service.Search(ctx, engine.SearchRequest{Workspace: ref, Query: "user login"}); !isMissingWorkspaceError(err) {
		t.Fatalf("维度待定时检索对不存在的目录应返回目录不存在的请求类错误: %v", err)
	}
}
