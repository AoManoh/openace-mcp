package localengine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestManyUncoveredFilesAnsweredWithDirectorySummary：缺向量的文件超过 50 个时，
// 查询照常走 hybrid 作答并写明 semantic-coverage-partial；uncovered_files 只列
// 前 50 个，uncovered_files_total 给出总数，正文 [COVERAGE] 行写明没列出的数量
// 与所在目录。原来这种情况返回 semantic-coverage-insufficient 错误，provider 故障
// 期间或一次改动超过 50 个文件、补嵌追上之前，所有检索都被拒绝。
func TestManyUncoveredFilesAnsweredWithDirectorySummary(t *testing.T) {
	s := newEmbedServer(t, 8)
	s.setFailWhen(func(texts []string) bool {
		for _, text := range texts {
			if strings.Contains(text, "uncovered_marker") {
				return true
			}
		}
		return false
	})
	e := newTestEngineWith(t, embedOptions(s.ts.URL, 8, 1, "policy-model"))
	root := newFixtureWorkspace(t)
	// 再放 100 个能正常嵌入的文件，让后面 60 个嵌入失败的文件加进来后覆盖率仍高于
	// 50% 的下限（低于下限按语义路不可用报错，见 TestLowCoverageRejected）。
	for i := 0; i < 100; i++ {
		writeFixture(t, root, fmt.Sprintf("ok/o%03d.py", i), fmt.Sprintf("def covered_%03d():\n    return %d\n", i, i))
	}
	ctx := context.Background()
	// 先让原有文件全部嵌入：失败的请求连续出现会让索引嵌入路径退避，若与原有
	// 文件交错，原有文件也可能一个向量都没有，那是 semantic-index-empty，不是
	// 这里要测的部分覆盖。
	if _, err := e.Sync(ctx, syncRequest(root)); err != nil {
		t.Fatalf("首次 Sync 应成功: %v", err)
	}
	const extra = 60
	for i := 0; i < extra; i++ {
		dir := filepath.Join(root, "gen", fmt.Sprintf("g%d", i%3))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("def uncovered_marker_%03d():\n    return %d\n", i, i)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("m%03d.py", i)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Sync(ctx, syncRequest(root)); err != nil {
		t.Fatalf("覆盖不足的 Sync 应照常返回: %v", err)
	}
	got, err := e.Search(ctx, searchRequest(root, policyQuery))
	if err != nil || got.RetrievalMode != "hybrid" || !strings.Contains(got.DegradedReason, "semantic-coverage-partial") {
		t.Fatalf("缺向量文件超过 50 个时应照常走 hybrid 并写明原因: %+v err=%v", got, err)
	}
	if len(got.UncoveredFiles) != uncoveredFilesLimit || got.UncoveredFilesTotal < extra {
		t.Fatalf("应列出前 %d 个并给出总数: listed=%d total=%d", uncoveredFilesLimit, len(got.UncoveredFiles), got.UncoveredFilesTotal)
	}
	unlisted := got.UncoveredFilesTotal - uncoveredFilesLimit
	if !strings.Contains(got.Text, fmt.Sprintf("%d more not listed, in: gen/", unlisted)) {
		t.Fatalf("正文应写明没列出的数量与所在目录: %q", got.Text[:min(len(got.Text), 1200)])
	}
}

// TestLowCoverageRejected：覆盖率低于 50% 时按语义路不可用报错（semantic-coverage-low），
// 错误写明覆盖率与缺向量的文件，不返回几乎全来自词法的结果。
func TestLowCoverageRejected(t *testing.T) {
	s := newEmbedServer(t, 8)
	s.setFailWhen(func(texts []string) bool {
		for _, text := range texts {
			if strings.Contains(text, "uncovered_marker") {
				return true
			}
		}
		return false
	})
	e := newTestEngineWith(t, embedOptions(s.ts.URL, 8, 1, "policy-model"))
	root := newFixtureWorkspace(t)
	ctx := context.Background()
	if _, err := e.Sync(ctx, syncRequest(root)); err != nil {
		t.Fatalf("首次 Sync 应成功: %v", err)
	}
	for i := 0; i < 60; i++ {
		writeFixture(t, root, fmt.Sprintf("gen/m%03d.py", i), fmt.Sprintf("def uncovered_marker_%03d():\n    return %d\n", i, i))
	}
	_, _ = e.Sync(ctx, syncRequest(root))
	_, err := e.Search(ctx, searchRequest(root, policyQuery))
	if err == nil || !strings.Contains(err.Error(), "semantic-coverage-low") || !strings.Contains(err.Error(), "below 50%") {
		t.Fatalf("覆盖率低于 50%% 时应报 semantic-coverage-low: %v", err)
	}
}
