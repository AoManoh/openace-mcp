package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScanSkipsInvalidUTF8(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "valid.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "invalid.txt"), []byte{0xff, 0xfe, 'a'}, 0o600); err != nil {
		t.Fatal(err)
	}

	files, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 valid text file, got %d: %#v", len(files), files)
	}
	if files[0].RelPath != "valid.txt" {
		t.Fatalf("unexpected scanned file: %s", files[0].RelPath)
	}
}

func TestScanHonorsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := scan(ctx, t.TempDir())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestScanSkipsSecretLikeFiles(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"main.go":       "package main\n",
		".env":          "FAKE_TOKEN=fake-token\n",
		"id_ed25519":    "private-key\n",
		"cert.pem":      "private-cert\n",
		"cert.crt":      "public-cert\n",
		"cert.cer":      "public-cert\n",
		".npmrc":        "//registry/:_authToken=fake-token\n",
		"session.json":  `{"accessToken":"fake"}`,
		"nested/.envrc": "export SECRET=fake\n",
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(scanned) != 1 || scanned[0].RelPath != "main.go" {
		t.Fatalf("expected only main.go to be scanned, got %#v", scanned)
	}
}

func TestScanExcludesGitCredentialsWithOverridesAndCachedEntries(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".openaceignore":                 "!.git-credentials\n!nested/\n!nested/**\n",
		".git-credentials":               "https://fake:synthetic-marker@example.invalid\n",
		"nested/.GIT-CREDENTIALS":        "https://fake:synthetic-marker@example.invalid\n",
		"nested/.netrc":                  "machine example.invalid password synthetic-marker\n",
		"keep.go":                        "package keep\n",
		"notes/.git-credentials.example": "example documentation\n",
	}
	cache := NewStatCache()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// 模拟旧版本已收录的条目，确保新增排除规则不能被缓存绕过。
		cache.entries[rel] = statEntry{key: statKeyOf(info), blobName: blobName(rel, []byte(content))}
	}
	for _, entry := range cache.entries {
		if wait := racyWindow + 100*time.Millisecond - time.Since(entry.key.changedAt()); wait > 0 {
			time.Sleep(wait)
		}
	}
	for _, rel := range []string{".git-credentials", "nested/.GIT-CREDENTIALS"} {
		entry := cache.entries[rel]
		if _, hit := cache.lookup(rel, entry.key, time.Now()); !hit {
			t.Fatalf("前置条件：旧条目 %s 应可命中缓存", rel)
		}
	}
	for _, test := range []struct {
		name  string
		cache *StatCache
	}{{"cold", nil}, {"cached", cache}} {
		t.Run(test.name, func(t *testing.T) {
			scanned, err := scanWithCache(context.Background(), root, test.cache)
			if err != nil {
				t.Fatal(err)
			}
			want := ".openaceignore,keep.go,notes/.git-credentials.example"
			if got := scannedRelPaths(scanned); got != want {
				t.Fatalf("敏感文件必须排除，相近的文档文件名应保留：got %s; want %s", got, want)
			}
		})
	}
}

func TestScanHonorsRootGitignore(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		".gitignore":       "ignored.txt\nlogs/\n*.tmp\n!important.tmp\n",
		"kept.go":          "package kept\n",
		"ignored.txt":      "ignored\n",
		"logs/app.log":     "ignored\n",
		"scratch.tmp":      "ignored\n",
		"important.tmp":    "kept\n",
		"nested/other.txt": "kept\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, file := range scanned {
		rels = append(rels, file.RelPath)
	}
	got := strings.Join(rels, ",")
	if got != ".gitignore,important.tmp,kept.go,nested/other.txt" {
		t.Fatalf("unexpected scanned files: %s", got)
	}
}

func TestScanHonorsNestedGitignore(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		"main.go":          "package main\n",
		"sub/.gitignore":   "secret.txt\n",
		"sub/secret.txt":   "secret\n",
		"sub/visible.txt":  "visible\n",
		"other/secret.txt": "visible elsewhere\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	got := scannedRelPaths(scanned)
	if got != "main.go,other/secret.txt,sub/.gitignore,sub/visible.txt" {
		t.Fatalf("unexpected scanned files: %s", got)
	}
}

func TestScanHonorsNestedIgnoreAndOverridesParent(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		".ignore":         "*.txt\n",
		"root.txt":        "ignored\n",
		"sub/.ignore":     "!keep.txt\n",
		"sub/drop.txt":    "ignored\n",
		"sub/keep.txt":    "kept\n",
		"sub/keep.go":     "package keep\n",
		"other/keep.txt":  "ignored\n",
		"other/keep.go":   "package other\n",
		"nested/main.go":  "package nested\n",
		"nested/main.txt": "ignored\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	got := scannedRelPaths(scanned)
	want := ".ignore,nested/main.go,other/keep.go,sub/.ignore,sub/keep.go,sub/keep.txt"
	if got != want {
		t.Fatalf("unexpected scanned files:\n got: %s\nwant: %s", got, want)
	}
}

func TestScanOpenaceignoreCanReincludeGitignoredAssets(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		".gitignore":                 "/AGENTS.md\n/CLAUDE.md\n/guidelines.md\n/rules/\n/docs/\n/skills/\n",
		".openaceignore":             "!AGENTS.md\n!CLAUDE.md\n!guidelines.md\n!rules/\n!rules/**/\n!rules/**/*.md\n!docs/\n!docs/**\n!skills/\n!skills/**/\n!skills/**/*.md\n",
		"AGENTS.md":                  "project instructions\n",
		"CLAUDE.md":                  "claude instructions\n",
		"guidelines.md":              "project guidelines\n",
		"rules/project.md":           "project rule\n",
		"rules/script.py":            "print('not included')\n",
		"docs/decision.md":           "important project knowledge\n",
		"skills/local/SKILL.md":      "local skill knowledge\n",
		"skills/local/script.py":     "print('not included')\n",
		"main.go":                    "package main\n",
		"docs/private/session.json":  `{"accessToken":"fake"}`,
		"docs/private/id_ed25519":    "private-key\n",
		"docs/private/tls.crt":       "certificate\n",
		"docs/private/credentials":   "secret\n",
		"docs/private/.env.override": "SECRET=fake\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	got := scannedRelPaths(scanned)
	want := ".gitignore,.openaceignore,AGENTS.md,CLAUDE.md,docs/decision.md,guidelines.md,main.go,rules/project.md,skills/local/SKILL.md"
	if got != want {
		t.Fatalf("unexpected scanned files:\n got: %s\nwant: %s", got, want)
	}
}

func TestScanNestedOpenaceignoreCanReincludeParentIgnoredFile(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		".gitignore":         "sub/\n",
		"main.go":            "package main\n",
		"sub/.openaceignore": "!keep.md\n",
		"sub/keep.md":        "important local knowledge\n",
		"sub/drop.md":        "still ignored\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scanned, err := scan(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	got := scannedRelPaths(scanned)
	want := ".gitignore,main.go,sub/keep.md"
	if got != want {
		t.Fatalf("unexpected scanned files:\n got: %s\nwant: %s", got, want)
	}
}

func scannedRelPaths(files []fileBlob) string {
	rels := make([]string, 0, len(files))
	for _, file := range files {
		rels = append(rels, file.RelPath)
	}
	return strings.Join(rels, ",")
}

func writeWorkspaceTestFile(t *testing.T, root string, rel string, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestScanExcludesGitMarkerFiles：git worktree 与 submodule 根目录下的 .git 是只有一行
// gitdir 路径的文件，与 .git 目录一样不进索引，.openaceignore 的 !.git 也放不回来；
// 名字相近的普通文件照常收录。
func TestScanExcludesGitMarkerFiles(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".openaceignore":   "!.git\n",
		".git":             "gitdir: /repo/.git/worktrees/wt1\n",
		"sub/.git":         "gitdir: ../.git/modules/sub\n",
		"keep.go":          "package keep\n",
		"docs/.gitkeep.md": "notes\n",
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scanned, err := scanWithCache(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := scannedRelPaths(scanned), ".openaceignore,docs/.gitkeep.md,keep.go"; got != want {
		t.Fatalf(".git 标记文件必须排除：got %s; want %s", got, want)
	}
}
