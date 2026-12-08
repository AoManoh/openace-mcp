package localengine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/AoManoh/openace-mcp/internal/index"
)

// syntheticCoverageManifest 构造一个 total 个文件的 manifest：前 uncovered 个
// 文件各缺 1 个向量，前 rejected 个文件各有 1 个被拒绝的 chunk（与缺向量的
// 文件错开），其余文件全覆盖。每个文件 4 个 chunk。
func syntheticCoverageManifest(total, uncovered, rejected int) *index.Manifest {
	files := make(map[string]index.FileEntry, total)
	vectors, rejectedCount := 0, 0
	for i := 0; i < total; i++ {
		entry := index.FileEntry{ContentHash: fmt.Sprintf("h%d", i), ChunkCount: 4, CoveredChunks: 4}
		switch {
		case i < uncovered:
			entry.CoveredChunks = 3
		case i < uncovered+rejected:
			entry.CoveredChunks, entry.RejectedChunks = 3, 1
		}
		vectors += entry.CoveredChunks
		rejectedCount += entry.RejectedChunks
		files[fmt.Sprintf("dir%03d/file%05d.go", i%100, i)] = entry
	}
	return &index.Manifest{
		Revision: "rev-synthetic", Files: files,
		Counts:      index.Counts{Files: total, Chunks: total * 4},
		VectorCount: vectors, RejectedCount: rejectedCount,
	}
}

// TestCoverageListingLimit：未覆盖文件恰好 50 个时全部列出；超过 50 个时只列
// 前 50 个（按路径排序），另给总数与没列出的文件所在目录，不返回拒绝作答的缺口
// （配置了 embedding 时照常作答，部分覆盖由 semantic-coverage-partial 横幅说明，
// OPENACE_QUALITY_STRICT=on 时由同一原因拒绝）。含被拒绝 chunk 的文件最多列
// 50 个，总数另行返回；被拒绝的 chunk 不让文件算作未覆盖。
func TestCoverageListingLimit(t *testing.T) {
	m := syntheticCoverageManifest(200, uncoveredFilesLimit, 70)
	g := coverageListing(m)
	if len(g.uncovered) != uncoveredFilesLimit || g.uncoveredTotal != uncoveredFilesLimit || len(g.unlistedDirs) != 0 {
		t.Fatalf("恰好 %d 个未覆盖文件应全部列出: listed=%d total=%d dirs=%v", uncoveredFilesLimit, len(g.uncovered), g.uncoveredTotal, g.unlistedDirs)
	}
	if len(g.rejected) != uncoveredFilesLimit || g.rejectedTotal != 70 {
		t.Fatalf("被拒绝文件应列 %d 个、总数 70: listed=%d total=%d", uncoveredFilesLimit, len(g.rejected), g.rejectedTotal)
	}
	for _, path := range g.rejected {
		if containsString(g.uncovered, path) {
			t.Fatalf("只含被拒绝 chunk 的文件不算未覆盖: %s", path)
		}
	}
	note := coverageNote(g)
	if !strings.Contains(note, "these 50 files yet") || !strings.Contains(note, "(+20 more)") || strings.Contains(note, "not listed") {
		t.Fatalf("正文提示应写明数量与未列出的被拒绝文件: %q", note)
	}

	m = syntheticCoverageManifest(200, uncoveredFilesLimit+1, 0)
	g = coverageListing(m)
	if len(g.uncovered) != uncoveredFilesLimit || g.uncoveredTotal != uncoveredFilesLimit+1 {
		t.Fatalf("51 个未覆盖文件应列出前 %d 个并给出总数: listed=%d total=%d", uncoveredFilesLimit, len(g.uncovered), g.uncoveredTotal)
	}
	if len(g.unlistedDirs) != 1 || g.unlistedDirs[0].dir != "dir050/" || g.unlistedDirs[0].files != 1 {
		t.Fatalf("没列出的那个文件应汇总到 dir050/: %v", g.unlistedDirs)
	}
	note = coverageNote(g)
	if !strings.Contains(note, "these 51 files yet") || !strings.Contains(note, "1 more not listed, in: dir050/ (1)") {
		t.Fatalf("正文提示应写明总数、未列出的数量与所在目录: %q", note)
	}
}

// TestCoverageListingDirectorySummary：没列出的缺向量文件按所在目录（最多取前
// 两级）汇总，文件多的目录在前，最多写 unlistedDirsLimit 个，其余目录只给个数。
func TestCoverageListingDirectorySummary(t *testing.T) {
	files := map[string]index.FileEntry{}
	add := func(path string) {
		files[path] = index.FileEntry{ContentHash: path, ChunkCount: 2, CoveredChunks: 1}
	}
	for i := 0; i < uncoveredFilesLimit; i++ {
		add(fmt.Sprintf("a/listed%03d.go", i))
	}
	for i := 0; i < 30; i++ {
		add(fmt.Sprintf("packages/server/src/deep/f%03d.ts", i))
	}
	for i := 0; i < 12; i++ {
		add(fmt.Sprintf("z%02d/one.md", i))
	}
	add("README-extra.md")
	m := &index.Manifest{Revision: "rev-dirs", Files: files, Counts: index.Counts{Files: len(files), Chunks: 2 * len(files)}, VectorCount: len(files)}
	g := coverageListing(m)
	if g.uncoveredTotal != uncoveredFilesLimit+43 || len(g.uncovered) != uncoveredFilesLimit {
		t.Fatalf("总数或列出数不对: total=%d listed=%d", g.uncoveredTotal, len(g.uncovered))
	}
	if len(g.unlistedDirs) != unlistedDirsLimit || g.unlistedDirs[0].dir != "packages/server/" || g.unlistedDirs[0].files != 30 {
		t.Fatalf("文件最多的目录应排第一并截到前两级: %v", g.unlistedDirs)
	}
	if g.unlistedDirsOther != 13-unlistedDirsLimit+1 {
		t.Fatalf("超出上限的目录数不对: other=%d dirs=%v", g.unlistedDirsOther, g.unlistedDirs)
	}
	note := coverageNote(g)
	if !strings.Contains(note, "43 more not listed, in: packages/server/ (30)") || !strings.Contains(note, fmt.Sprintf("+%d more directories", g.unlistedDirsOther)) {
		t.Fatalf("目录汇总文本不对: %q", note)
	}
}

// BenchmarkCoverageListing 测 1.5 万个文件（与本机最大的真实工作区同量级）
// 的 manifest 上列出覆盖缺口的耗时；只在覆盖不完整或有被拒绝内容时执行。
func BenchmarkCoverageListing(b *testing.B) {
	m := syntheticCoverageManifest(15000, 30, 30)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		coverageListing(m)
	}
}
