package localengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newWorktreeOf 在 main 下登记一个 worktree 目录（main/.git/worktrees/<name>），
// 把 main 的三个源文件复制过去，写入指向它的 .git 文件，返回 worktree 根目录。
func newWorktreeOf(t *testing.T, main, name string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(main, ".git", "worktrees", name), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := t.TempDir()
	for _, rel := range []string{"main.go", "util.py", "README.md"} {
		data, err := os.ReadFile(filepath.Join(main, rel))
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, wt, rel, string(data))
	}
	writeFixture(t, wt, ".git", "gitdir: "+filepath.Join(main, ".git", "worktrees", name)+"\n")
	return wt
}

// TestWorktreeFirstBuildSeedsFromMain：git worktree 的首次构建从主仓库已发布的
// revision 起步，只为与主仓库不同的文件送审嵌入，检索能找到 worktree 独有的内容；
// 关闭 OPENACE_WORKTREE_SEED 时照旧全量构建。
func TestWorktreeFirstBuildSeedsFromMain(t *testing.T) {
	for _, seedOn := range []bool{true, false} {
		s := newEmbedServer(t, 8)
		var mu sync.Mutex
		var logs []string
		opts := embedOptions(s.ts.URL, 8, 4, "seed-model")
		opts.WorktreeSeed = seedOn
		opts.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, format)
		}
		e := newTestEngineWith(t, opts)
		ctx := context.Background()
		main := newFixtureWorkspace(t)
		if _, err := e.Sync(ctx, syncRequest(main)); err != nil {
			t.Fatalf("主仓库同步失败: %v", err)
		}
		before := s.callCount()
		wt := newWorktreeOf(t, main, "wt1")
		writeFixture(t, wt, "util.py", fixtureUtilPy+"\n\ndef worktree_only_marker():\n    return 'only in the worktree'\n")
		if _, err := e.Sync(ctx, syncRequest(wt)); err != nil {
			t.Fatalf("worktree 同步失败: %v", err)
		}
		mu.Lock()
		seeded := false
		for _, line := range logs {
			if strings.Contains(line, "seeded worktree index") {
				seeded = true
			}
		}
		mu.Unlock()
		if seeded != seedOn {
			t.Fatalf("seed=%v 时起步日志出现=%v", seedOn, seeded)
		}
		sent := strings.Join(s.textsSince(before), "\n")
		if seedOn && strings.Contains(sent, "HandleLogin") {
			t.Fatalf("起步后与主仓库相同的 main.go 不应再送审嵌入: %q", sent)
		}
		if !strings.Contains(sent, "worktree_only_marker") {
			t.Fatalf("worktree 独有的改动应送审嵌入: %q", sent)
		}
		got, err := e.Search(ctx, searchRequest(wt, "worktree_only_marker"))
		if err != nil || !strings.Contains(got.Text, "util.py") || !strings.Contains(got.Text, "worktree_only_marker") {
			t.Fatalf("worktree 检索应找到独有内容: err=%v text=%q", err, got.Text)
		}
		for _, line := range strings.Split(got.Text, "\n") {
			if strings.HasPrefix(line, "## ") && strings.Contains(line, main) {
				t.Fatalf("worktree 结果的路径不应指向主仓库: %q", line)
			}
		}
	}
}

// TestGitMainWorktree：.git 文件指向 <主仓库>/.git/worktrees/<名字> 时识别出主仓库；
// .git 是目录、内容不是 gitdir 或指向别处时不识别。
func TestGitMainWorktree(t *testing.T) {
	main := newFixtureWorkspace(t)
	wt := newWorktreeOf(t, main, "wt2")
	if got, ok := gitMainWorktree(wt); !ok || filepath.Clean(got) != filepath.Clean(main) {
		t.Fatalf("应识别出主仓库 %s，实际 %q ok=%v", main, got, ok)
	}
	if _, ok := gitMainWorktree(main); ok {
		t.Fatal("主仓库自身（.git 是目录）不应识别为 worktree")
	}
	other := t.TempDir()
	writeFixture(t, other, ".git", "gitdir: /nonexistent/repo/.git/modules/sub\n")
	if _, ok := gitMainWorktree(other); ok {
		t.Fatal("指向 submodule 等非 worktrees 目录时不应识别")
	}
}
