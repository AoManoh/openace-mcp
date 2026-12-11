package workspace

import (
	"math/rand"
	pathpkg "path"
	"path/filepath"
	"strings"
	"testing"
)

// assertParsedRulesEqual 使用现行解析函数与 legacy 副本分别解析同一规则文本，
// 断言规则条数及每条规则的六个原有字段逐项相同。
func assertParsedRulesEqual(t testing.TB, raw string, base string, layer ignoreLayer) (ignoreRules, ignoreRules) {
	t.Helper()
	newRules := parseIgnoreRulesWithBase(raw, base, layer)
	oldRules := legacyParseIgnoreRulesWithBase(raw, base, layer)
	if len(newRules) != len(oldRules) {
		t.Fatalf("parse rule count mismatch: raw=%q base=%q layer=%d got=%d want=%d", raw, base, layer, len(newRules), len(oldRules))
	}
	for i := range newRules {
		nr := newRules[i]
		or := oldRules[i]
		if nr.pattern != or.pattern ||
			nr.base != or.base ||
			nr.layer != or.layer ||
			nr.negated != or.negated ||
			nr.dirOnly != or.dirOnly ||
			nr.anchored != or.anchored {
			t.Fatalf(
				"parsed rule[%d] mismatch: raw=%q base=%q layer=%d got={pattern:%q base:%q layer:%d negated:%v dirOnly:%v anchored:%v} want={pattern:%q base:%q layer:%d negated:%v dirOnly:%v anchored:%v}",
				i, raw, base, layer,
				nr.pattern, nr.base, nr.layer, nr.negated, nr.dirOnly, nr.anchored,
				or.pattern, or.base, or.layer, or.negated, or.dirOnly, or.anchored,
			)
		}
	}
	return newRules, oldRules
}

// assertSingleRuleEquivalent 对同一条规则在现行实现与 legacy 副本上比较 relForBase 与 matches。
func assertSingleRuleEquivalent(t testing.TB, raw string, newRule *ignoreRule, oldRule *ignoreRule, rel string, isDir bool) bool {
	t.Helper()
	gotSub, gotOK := newRule.relForBase(rel)
	wantSub, wantOK := legacyRelForBase(*oldRule, rel)
	if gotSub != wantSub || gotOK != wantOK {
		t.Fatalf(
			"relForBase mismatch: raw=%q base=%q negated=%v dirOnly=%v anchored=%v rel=%q isDir=%v got=(%q,%v) want=(%q,%v)",
			raw, newRule.base, newRule.negated, newRule.dirOnly, newRule.anchored, rel, isDir,
			gotSub, gotOK, wantSub, wantOK,
		)
	}
	got := newRule.matches(rel, isDir)
	want := legacyRuleMatches(*oldRule, rel, isDir)
	if got != want {
		t.Fatalf(
			"matches mismatch: raw=%q base=%q negated=%v dirOnly=%v anchored=%v rel=%q isDir=%v got=%v want=%v",
			raw, newRule.base, newRule.negated, newRule.dirOnly, newRule.anchored, rel, isDir,
			got, want,
		)
	}
	return got
}

func TestIgnoreMatchEquivalentOnCorpus(t *testing.T) {
	patterns := []string{
		// 字面名
		"node_modules",
		"dist",
		"build",
		"README.md",
		"foo",
		"a",
		"b",
		"sub",
		"x.log",
		"very_long_literal_directory_name_over_thirty_two_bytes",
		// *.ext
		"*.log",
		"*.tmp",
		"*.go",
		"*.tar.gz",
		"*.中文",
		"*.py[cod]",
		"[Dd]ebug*",
		"*x?yz*",
		"npm-debug.log*",
		".env.*",
		// 前缀*
		"build-*",
		"cache_*",
		"temp*",
		"a*",
		"pkg*",
		// *中间*
		"*cache*",
		"*test*",
		"a*b",
		"pre*mid*suf",
		"*[*",
		// ?
		"?.log",
		"a?b",
		"file_?.txt",
		"?",
		// 字符类
		"[abc]",
		"[a-z].tmp",
		"[^a]",
		"[!a]",
		"file_[0-9].txt",
		"a[/]b",
		"[a-z][0-9]*",
		// 未闭合的 [
		"[",
		"a[b",
		"file[.log",
		"**/[",
		"a/[/b",
		// 反斜杠转义与特殊反斜杠
		`\#tag`,
		`a\*b`,
		`foo\`,
		`a\?b`,
		`\[lit\]`,
		`\!bang`,
		`dir\sub`,
		// 以 / 开头
		"/dist",
		"/*.log",
		"/a*",
		"/build/out",
		"/a/b/c",
		"/very_long_anchored_path_pattern_over_32_bytes/sub",
		// 含 / 的路径模式
		"docs/build",
		"a/b",
		"a/b/c",
		"sub/file.txt",
		"dir/*.log",
		"a/[0-9]/b",
		"a/b/c/d/e",
		"very_long_prefix_directory_name_over_32_bytes/inner/target",
		// ** 各种位置与连续 **
		"**/foo",
		"**/*.log",
		"**/a/b",
		"**/a[/]b",
		"a/**/b",
		"a/**/b/**/c",
		"docs/**/*.md",
		"docs/**",
		"a/b/**",
		"sub/**",
		"**",
		"**/**",
		"a/**/**/b",
		"/**/**",
		// * 单独出现
		"*",
		"/*",
		// 中文文件名
		"中文",
		"中文/*.文档",
		"目录/测试文件.txt",
		"**/中文目录",
		// 含空格与 . 开头
		".env",
		".cache",
		".hidden/file",
		"my file.txt",
		"dir with space/sub file",
		"a b/*.txt",
	}
	if len(patterns) < 60 {
		t.Fatalf("corpus pattern count %d < 60", len(patterns))
	}

	paths := []string{
		// 单段
		"node_modules",
		"dist",
		"build",
		"README.md",
		"foo",
		"a",
		"b",
		"c",
		"sub",
		"x.log",
		"a.tmp",
		"app.pyc",
		"Debug.txt",
		"ax1yz",
		"npm-debug.log.1",
		".env.local",
		"1",
		"[",
		"a[b",
		"a*b",
		`a\*b`,
		"#tag",
		`\#tag`,
		`foo\`,
		".env",
		".cache",
		"中文",
		"my file.txt",
		"file_1.txt",
		"a1b",
		"pre_mid_suf",
		"very_long_literal_directory_name_over_thirty_two_bytes",
		// 多段（到 6 层）
		"a/b",
		"a/b/c",
		"a/b/c/d",
		"a/b/c/d/e",
		"a/b/c/d/e/f",
		"dir/x.log",
		"dir/sub/x.log",
		"docs/build",
		"docs/build/out.txt",
		"docs/a/b/c.md",
		"docs/keep.md",
		"a/1/b",
		"a/x",
		"a/x/f",
		"x/a/b",
		"a/x/b/y/c",
		// 与模式同名或位于同名目录之内
		"node_modules/pkg/index.js",
		"dist/app.js",
		"build/out/bin",
		"build-1/a/b",
		"cache_1/x",
		"my file.txt/child",
		"dir with space/sub file/nested",
		".hidden/file",
		".hidden/file/deep",
		"very_long_literal_directory_name_over_thirty_two_bytes/leaf.go",
		"very_long_prefix_directory_name_over_32_bytes/inner/target",
		"very_long_prefix_directory_name_over_32_bytes/inner/target/leaf.go",
		"very_long_anchored_path_pattern_over_32_bytes/sub/leaf",
		// 名字里含 *、[、空格、中文
		"sub/[",
		"a/[/b",
		"dir/a*b",
		"dir/file[.log",
		"dir/a b/c.txt",
		"中文/测试.文档",
		"目录/测试文件.txt",
		"x/中文目录/a",
		"x/中文/y.中文",
		"dir/a?b",
		"dir/[lit]",
		// 针对 base="sub" 与 base="a/b"
		"sub/node_modules",
		"sub/node_modules/x",
		"sub/x.log",
		"sub/dir/x.log",
		"sub/docs/build/x",
		"sub/a/b/c/d/e",
		"sub/a/[/b",
		"sub/x/a/b",
		"sub/中文/测试.文档",
		"sub/my file.txt",
		"sub2/x.log",
		"a/b/node_modules",
		"a/b/x.log",
		"a/b/dir/x.log",
		"a/b/docs/build",
		"a/b/docs/build/out",
		"a/b/sub/[",
		"a/b/x/a/b",
		"a/b/a/b/c/d",
		"a/b2/x.log",
		// 未规范化输入
		"a//b",
		"./a",
		"a/",
		"/a",
		"/a//",
		"a/../b",
		"",
		"/",
		".",
		"sub//x.log",
		"./sub/x.log",
		"a/b/",
		"a/b//c",
	}
	if len(paths) < 80 {
		t.Fatalf("corpus path count %d < 80", len(paths))
	}

	bases := []string{"", "sub", "a/b"}
	bools := []bool{false, true}

	var compared int
	var hits int
	for _, pat := range patterns {
		for _, base := range bases {
			for _, addNeg := range bools {
				for _, addSlash := range bools {
					raw := pat
					if addNeg {
						raw = "!" + raw
					}
					if addSlash {
						raw = raw + "/"
					}
					newRules, oldRules := assertParsedRulesEqual(t, raw, base, ignoreLayerGit)
					for _, rel := range paths {
						for _, isDir := range bools {
							for i := range newRules {
								if assertSingleRuleEquivalent(t, raw, &newRules[i], &oldRules[i], rel, isDir) {
									hits++
								}
								compared++
							}
							gotSet := newRules.Match(rel, isDir)
							wantSet := legacyRulesMatch(oldRules, rel, isDir)
							if gotSet != wantSet {
								t.Fatalf(
									"ignoreRules.Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v",
									raw, base, rel, isDir, gotSet, wantSet,
								)
							}
						}
					}
				}
			}
		}
	}
	if hits == 0 {
		t.Fatalf("expected non-zero hits across corpus, compared=%d", compared)
	}
	t.Logf("corpus differential: patterns=%d paths=%d compared=%d hits=%d", len(patterns), len(paths), compared, hits)
}

func TestIgnoreMatchEquivalentRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(20261211))

	patTokens := []string{
		"a", "b", "c", "sub", "pkg", "docs", "dist", "node_modules", "x.log",
		"*", "**", "?", "*.log", "a*", "*b*", "a?b",
		"*.py[cod]", "[Dd]ebug*", "*x?yz*", "npm-debug.log*", ".env.*",
		"[abc]", "[a-z]", "[^a]", "[!a]", "[", "a[b", "a[/]b",
		`a\*b`, `\#tag`, `foo\`, `a\b`,
		"中文", "中文*", "a b", ".env", ".cache",
		"very_long_segment_for_prefix_test_over_32_bytes",
	}
	pathTokens := []string{
		"a", "b", "c", "sub", "sub2", "pkg", "pkg2", "docs", "dist", "node_modules",
		"x.log", "y.tmp", "app.pyc", "Debug1", "ax1yz", "npm-debug.log.1", ".env.local", "1", "a1b", "ab", "[", "a[b", "a*b", "#tag", `foo\`,
		"中文", "中文1", "a b", ".env", ".cache", ".", "..", "",
		"very_long_segment_for_prefix_test_over_32_bytes",
	}
	rawChars := []rune{'a', 'b', 'c', '/', '*', '?', '[', ']', '^', '-', '\\', '.', ' ', '#', '!', '中', '文'}
	bases := []string{"", "", "", "sub", "a/b", "pkg", "中文"}

	genTokenPattern := func() string {
		segs := 1 + rng.Intn(4)
		parts := make([]string, segs)
		for i := 0; i < segs; i++ {
			parts[i] = patTokens[rng.Intn(len(patTokens))]
		}
		raw := strings.Join(parts, "/")
		if rng.Intn(3) == 0 {
			raw = "/" + raw
		}
		if rng.Intn(3) == 0 {
			raw = raw + "/"
		}
		if rng.Intn(4) == 0 {
			raw = "!" + raw
		}
		return raw
	}

	genCharString := func(maxLen int) string {
		n := 1 + rng.Intn(maxLen)
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteRune(rawChars[rng.Intn(len(rawChars))])
		}
		return b.String()
	}

	genPath := func(base string, hint string) string {
		var rel string
		if rng.Intn(4) == 0 {
			rel = genCharString(14)
		} else {
			segs := 1 + rng.Intn(6)
			parts := make([]string, segs)
			for i := 0; i < segs; i++ {
				if hint != "" && rng.Intn(5) == 0 {
					parts[i] = hint
				} else {
					parts[i] = pathTokens[rng.Intn(len(pathTokens))]
				}
			}
			rel = strings.Join(parts, "/")
		}
		if base != "" && rng.Intn(3) != 0 {
			rel = base + "/" + rel
		}
		switch rng.Intn(12) {
		case 0:
			rel = "/" + rel
		case 1:
			rel = rel + "/"
		case 2:
			rel = "./" + rel
		case 3:
			rel = strings.Replace(rel, "/", "//", 1)
		}
		return rel
	}

	const targetComparisons = 220_000
	var compared int
	var hits int

	// 批量生成随机规则并搭配多条随机路径，既保证总比较组数超过 20 万，又覆盖大量不同规则文本与路径。
	for compared < targetComparisons {
		var raw string
		if rng.Intn(3) == 0 {
			raw = genCharString(12)
		} else {
			raw = genTokenPattern()
		}
		base := bases[rng.Intn(len(bases))]
		newRules, oldRules := assertParsedRulesEqual(t, raw, base, ignoreLayerGit)
		if len(newRules) == 0 {
			continue
		}
		hint := ""
		if segs := strings.Split(newRules[0].pattern, "/"); len(segs) > 0 {
			hint = segs[rng.Intn(len(segs))]
		}
		for p := 0; p < 5 && compared < targetComparisons; p++ {
			rel := genPath(base, hint)
			isDir := rng.Intn(2) == 1
			for i := range newRules {
				if assertSingleRuleEquivalent(t, raw, &newRules[i], &oldRules[i], rel, isDir) {
					hits++
				}
				compared++
			}
			gotSet := newRules.Match(rel, isDir)
			wantSet := legacyRulesMatch(oldRules, rel, isDir)
			if gotSet != wantSet {
				t.Fatalf(
					"random ignoreRules.Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v",
					raw, base, rel, isDir, gotSet, wantSet,
				)
			}
		}
	}

	if hits == 0 {
		t.Fatalf("random differential had 0 hits out of %d comparisons", compared)
	}
	t.Logf("random differential: compared=%d hits=%d", compared, hits)
}

func TestIgnoreRuleSetsEquivalent(t *testing.T) {
	type layerSpec struct {
		base  string
		layer ignoreLayer
		data  string
	}
	specs := []layerSpec{
		{
			base:  "",
			layer: ignoreLayerDefault,
			data:  defaultIgnoreRuleData,
		},
		{
			base:  "",
			layer: ignoreLayerGit,
			data: strings.Join([]string{
				"*.log",
				"!important.log",
				"/root-only.txt",
				"docs/build/",
				"sub/gen/**",
				"a/**/secret.txt",
				"very_long_root_ignored_directory_name_over_32_bytes/sub",
				"**/[",
				"**/a[/]b",
			}, "\n"),
		},
		{
			base:  "",
			layer: ignoreLayerOpenace,
			data: strings.Join([]string{
				"!docs/build/keep.md",
				"!sub/gen/keep/**",
				"force-drop.txt",
			}, "\n"),
		},
		{
			base:  "sub",
			layer: ignoreLayerGit,
			data: strings.Join([]string{
				"*.tmp",
				"!keep.tmp",
				"!/sub-anchored.log",
				"deep/cache/",
				"nested/*.out",
			}, "\n"),
		},
		{
			base:  "sub",
			layer: ignoreLayerOpenace,
			data: strings.Join([]string{
				"!deep/cache/pin.txt",
				"sub-openace-drop.md",
			}, "\n"),
		},
		{
			base:  "sub/deep",
			layer: ignoreLayerGit,
			data: strings.Join([]string{
				"*.bak",
				"!keep.bak",
				"local/",
				"!important.log",
				"cache/*.bin",
			}, "\n"),
		},
		{
			base:  "sub/deep",
			layer: ignoreLayerOpenace,
			data: strings.Join([]string{
				"!local/readme.md",
				"!keep.bak",
				"never-index.go",
			}, "\n"),
		},
	}

	var newFlat, oldFlat ignoreRules
	frameDirs := []string{"", "sub", "sub/deep"}
	newByFrame := map[string]ignoreRules{}
	oldByFrame := map[string]ignoreRules{}

	for _, sp := range specs {
		nr, or := assertParsedRulesEqual(t, sp.data, sp.base, sp.layer)
		newFlat = append(newFlat, nr...)
		oldFlat = append(oldFlat, or...)
		newByFrame[sp.base] = append(newByFrame[sp.base], nr...)
		oldByFrame[sp.base] = append(oldByFrame[sp.base], or...)
	}

	var newStack, oldStack ruleStack
	for _, dir := range frameDirs {
		newStack.push(dir, newByFrame[dir])
		oldStack.push(dir, oldByFrame[dir])
	}

	testPaths := []string{
		"main.go",
		"app.log",
		"important.log",
		"root-only.txt",
		"sub/root-only.txt",
		"node_modules",
		"node_modules/pkg/index.js",
		"docs/build",
		"docs/build/out.js",
		"docs/build/keep.md",
		"force-drop.txt",
		"sub/force-drop.txt",
		"sub/a.tmp",
		"sub/keep.tmp",
		"sub/sub-anchored.log",
		"sub/deep/sub-anchored.log",
		"sub/gen",
		"sub/gen/a.go",
		"sub/gen/keep/doc.md",
		"sub/sub-openace-drop.md",
		"sub/nested/x.out",
		"sub/deep/cache",
		"sub/deep/cache/a.bin",
		"sub/deep/cache/pin.txt",
		"sub/deep/a.bak",
		"sub/deep/keep.bak",
		"sub/deep/local",
		"sub/deep/local/a.txt",
		"sub/deep/local/readme.md",
		"sub/deep/never-index.go",
		"sub/deep/important.log",
		"sub/deep/x.log",
		"sub/deep/[",
		"sub/deep/x/a/b",
		"a/b/c/secret.txt",
		"very_long_root_ignored_directory_name_over_32_bytes/sub/file.go",
		"./sub/deep/a.bak",
		"sub//deep/local/readme.md",
		"",
		"/",
	}

	var ruleChecks, setChecks int
	for _, rel := range testPaths {
		cleanRel := pathpkg.Clean(filepath.ToSlash(rel))
		for _, isDir := range []bool{false, true} {
			// 先逐条比较单条规则（防止规则集最终结果中两处差异互相抵消）
			for i := range newFlat {
				assertSingleRuleEquivalent(t, newFlat[i].pattern, &newFlat[i], &oldFlat[i], rel, isDir)
				if cleanRel != "." && cleanRel != "" {
					assertSingleRuleEquivalent(t, newFlat[i].pattern, &newFlat[i], &oldFlat[i], cleanRel, isDir)
				}
				ruleChecks++
			}
			for f := range newStack {
				for i := range newStack[f].rules {
					nr := &newStack[f].rules[i]
					or := &oldStack[f].rules[i]
					assertSingleRuleEquivalent(t, nr.pattern, nr, or, rel, isDir)
					if cleanRel != "." && cleanRel != "" {
						assertSingleRuleEquivalent(t, nr.pattern, nr, or, cleanRel, isDir)
					}
					ruleChecks++
				}
			}

			gotFlat := newFlat.Match(rel, isDir)
			wantFlat := legacyRulesMatch(oldFlat, rel, isDir)
			if gotFlat != wantFlat {
				t.Fatalf("ignoreRules.Match mismatch: rel=%q isDir=%v got=%v want=%v", rel, isDir, gotFlat, wantFlat)
			}

			gotStack := newStack.Match(rel, isDir)
			wantStack := legacyStackMatch(oldStack, rel, isDir)
			if gotStack != wantStack {
				t.Fatalf("ruleStack.Match mismatch: rel=%q isDir=%v got=%v want=%v", rel, isDir, gotStack, wantStack)
			}
			// 三层规则栈与全量平铺规则集在同路径上也必须一致
			if gotStack != gotFlat {
				t.Fatalf("ruleStack.Match != ignoreRules.Match: rel=%q isDir=%v stack=%v flat=%v", rel, isDir, gotStack, gotFlat)
			}
			setChecks++
		}
	}
	t.Logf("rule sets differential: ruleChecks=%d setChecks=%d", ruleChecks, setChecks)
}

func TestIgnoreMatchDirectedCases(t *testing.T) {
	t.Run("unnormalized_paths_direct_and_match", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			base string
		}{
			{name: "literal_a", raw: "a", base: ""},
			{name: "literal_b", raw: "b", base: ""},
			{name: "dir_a", raw: "a/", base: ""},
			{name: "anchored_a", raw: "/a", base: ""},
			{name: "path_ab", raw: "a/b", base: ""},
			{name: "wildcard_star", raw: "*", base: ""},
			{name: "neg_star", raw: "!*", base: ""},
			{name: "double_star", raw: "**", base: ""},
			{name: "dir_double_star", raw: "a/**", base: ""},
			{name: "base_a_literal_b", raw: "b", base: "a"},
		}
		rels := []string{"", "/", "/a", "a/", "a//b", "/a//", "a/../b", "./a"}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				newRules, oldRules := assertParsedRulesEqual(t, tc.raw, tc.base, ignoreLayerGit)
				newStack := ruleStack{{dirRel: tc.base, rules: newRules}}
				oldStack := ruleStack{{dirRel: tc.base, rules: oldRules}}
				for _, rel := range rels {
					for _, isDir := range []bool{false, true} {
						for i := range newRules {
							assertSingleRuleEquivalent(t, tc.raw, &newRules[i], &oldRules[i], rel, isDir)
						}
						gotRules := newRules.Match(rel, isDir)
						wantRules := legacyRulesMatch(oldRules, rel, isDir)
						if gotRules != wantRules {
							t.Fatalf("Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, rel, isDir, gotRules, wantRules)
						}
						gotStack := newStack.Match(rel, isDir)
						wantStack := legacyStackMatch(oldStack, rel, isDir)
						if gotStack != wantStack {
							t.Fatalf("stack Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, rel, isDir, gotStack, wantStack)
						}
					}
				}
			})
		}
	})

	t.Run("base_boundary_cases", func(t *testing.T) {
		cases := []struct {
			name  string
			raw   string
			base  string
			rel   string
			isDir bool
		}{
			{name: "base_equals_rel_file", raw: "*", base: "pkg", rel: "pkg", isDir: false},
			{name: "base_equals_rel_dir", raw: "pkg/", base: "pkg", rel: "pkg", isDir: true},
			{name: "base_is_parent_file", raw: "x", base: "pkg", rel: "pkg/x", isDir: false},
			{name: "base_is_ancestor_dir", raw: "sub/x", base: "pkg", rel: "pkg/sub/x", isDir: true},
			{name: "base_string_prefix_only", raw: "x", base: "pkg", rel: "pkg2/x", isDir: false},
			{name: "base_string_prefix_star", raw: "*", base: "pkg", rel: "pkg2/x", isDir: false},
			{name: "nested_base_equals", raw: "*", base: "a/b", rel: "a/b", isDir: true},
			{name: "nested_base_prefix_only", raw: "*", base: "a/b", rel: "a/b2/x", isDir: false},
			{name: "nested_base_inside", raw: "x", base: "a/b", rel: "a/b/x", isDir: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				newRules, oldRules := assertParsedRulesEqual(t, tc.raw, tc.base, ignoreLayerGit)
				for i := range newRules {
					assertSingleRuleEquivalent(t, tc.raw, &newRules[i], &oldRules[i], tc.rel, tc.isDir)
				}
				got := newRules.Match(tc.rel, tc.isDir)
				want := legacyRulesMatch(oldRules, tc.rel, tc.isDir)
				if got != want {
					t.Fatalf("Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, tc.rel, tc.isDir, got, want)
				}
			})
		}
	})

	t.Run("anchored_negated_dironly_combinations_and_double_star_dir", func(t *testing.T) {
		type comboCase struct {
			name  string
			raw   string
			rel   string
			isDir bool
		}
		var cases []comboCase
		for _, stem := range []string{"foo", "a/b", "*.log", "a/**"} {
			for _, neg := range []bool{false, true} {
				for _, anc := range []bool{false, true} {
					for _, dir := range []bool{false, true} {
						raw := stem
						if anc {
							raw = "/" + raw
						}
						if dir {
							raw = raw + "/"
						}
						if neg {
							raw = "!" + raw
						}
						for _, target := range []struct {
							rel   string
							isDir bool
						}{
							{"foo", false},
							{"foo", true},
							{"sub/foo", false},
							{"sub/foo", true},
							{"foo/bar", false},
							{"a/b", false},
							{"a/b", true},
							{"a/b/c", false},
							{"a/x", false},
							{"a/x", true},
							{"a/x/f", false},
							{"x.log", false},
							{"dir/x.log", false},
						} {
							cases = append(cases, comboCase{
								name:  raw + "|" + target.rel,
								raw:   raw,
								rel:   target.rel,
								isDir: target.isDir,
							})
						}
					}
				}
			}
		}
		for _, tc := range cases {
			newRules, oldRules := assertParsedRulesEqual(t, tc.raw, "", ignoreLayerGit)
			for i := range newRules {
				assertSingleRuleEquivalent(t, tc.raw, &newRules[i], &oldRules[i], tc.rel, tc.isDir)
			}
			got := newRules.Match(tc.rel, tc.isDir)
			want := legacyRulesMatch(oldRules, tc.rel, tc.isDir)
			if got != want {
				t.Fatalf("Match mismatch: raw=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.rel, tc.isDir, got, want)
			}
		}

		// 显式核对 a/**/ 对普通文件 a/x、a/x/f 与目录 a/x 的语义
		explicit := []struct {
			name  string
			rel   string
			isDir bool
		}{
			{name: "a_x_file", rel: "a/x", isDir: false},
			{name: "a_x_f_file", rel: "a/x/f", isDir: false},
			{name: "a_x_dir", rel: "a/x", isDir: true},
		}
		newRules, oldRules := assertParsedRulesEqual(t, "a/**/", "", ignoreLayerGit)
		for _, tc := range explicit {
			t.Run(tc.name, func(t *testing.T) {
				assertSingleRuleEquivalent(t, "a/**/", &newRules[0], &oldRules[0], tc.rel, tc.isDir)
				got := newRules.Match(tc.rel, tc.isDir)
				want := legacyRulesMatch(oldRules, tc.rel, tc.isDir)
				if got != want {
					t.Fatalf("a/**/ Match mismatch: rel=%q isDir=%v got=%v want=%v", tc.rel, tc.isDir, got, want)
				}
			})
		}
	})

	t.Run("review_counterexamples", func(t *testing.T) {
		cases := []struct {
			name        string
			raw         string
			rel         string
			isDir       bool
			wantMatched bool
		}{
			{name: "double_star_unclosed_bracket_literal_segment", raw: "**/[", rel: "sub/[", isDir: false, wantMatched: true},
			{name: "double_star_charclass_slash_whole_match", raw: "**/a[/]b", rel: "x/a/b", isDir: false, wantMatched: true},
			{name: "anchored_suffix_nested_no_match", raw: "/*.log", rel: "dir/x.log", isDir: false, wantMatched: false},
			{name: "anchored_suffix_root_match", raw: "/*.log", rel: "x.log", isDir: false, wantMatched: true},
			{name: "anchored_prefix_nested_no_match", raw: "/a*", rel: "a/x", isDir: false, wantMatched: false},
			{name: "negated_star_on_slash", raw: "!*", rel: "/", isDir: true, wantMatched: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				newRules, oldRules := assertParsedRulesEqual(t, tc.raw, "", ignoreLayerGit)
				matched := assertSingleRuleEquivalent(t, tc.raw, &newRules[0], &oldRules[0], tc.rel, tc.isDir)
				if matched != tc.wantMatched {
					t.Fatalf("unexpected match result: raw=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.rel, tc.isDir, matched, tc.wantMatched)
				}
				gotSet := newRules.Match(tc.rel, tc.isDir)
				wantSet := legacyRulesMatch(oldRules, tc.rel, tc.isDir)
				if gotSet != wantSet {
					t.Fatalf("Match mismatch: raw=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.rel, tc.isDir, gotSet, wantSet)
				}
			})
		}
	})

	t.Run("rule_override_and_layer_precedence", func(t *testing.T) {
		type ruleSpec struct {
			base  string
			layer ignoreLayer
			data  string
		}
		cases := []struct {
			name  string
			specs []ruleSpec
			rels  []string
		}{
			{
				name: "same_layer_forward",
				specs: []ruleSpec{
					{base: "", layer: ignoreLayerGit, data: "*.log\n!keep.log\n"},
				},
				rels: []string{"keep.log", "drop.log", "sub/keep.log"},
			},
			{
				name: "same_layer_reverse",
				specs: []ruleSpec{
					{base: "", layer: ignoreLayerGit, data: "!keep.log\n*.log\n"},
				},
				rels: []string{"keep.log", "drop.log", "sub/keep.log"},
			},
			{
				name: "root_ignore_child_reinclude",
				specs: []ruleSpec{
					{base: "", layer: ignoreLayerGit, data: "*.log\n"},
					{base: "sub", layer: ignoreLayerGit, data: "!keep.log\n"},
				},
				rels: []string{"keep.log", "sub/keep.log", "sub/drop.log"},
			},
			{
				name: "root_reinclude_child_ignore",
				specs: []ruleSpec{
					{base: "", layer: ignoreLayerGit, data: "*.log\n!keep.log\n"},
					{base: "sub", layer: ignoreLayerGit, data: "keep.log\n"},
				},
				rels: []string{"keep.log", "sub/keep.log", "sub/drop.log"},
			},
			{
				name: "openace_overrides_git_both_directions",
				specs: []ruleSpec{
					{base: "", layer: ignoreLayerOpenace, data: "!ignored.txt\nforce.go\n"},
					{base: "", layer: ignoreLayerGit, data: "ignored.txt\n!force.go\n"},
				},
				rels: []string{"ignored.txt", "sub/ignored.txt", "force.go", "sub/force.go"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var newRules, oldRules ignoreRules
				var newStack, oldStack ruleStack
				for _, sp := range tc.specs {
					nr, or := assertParsedRulesEqual(t, sp.data, sp.base, sp.layer)
					newRules = append(newRules, nr...)
					oldRules = append(oldRules, or...)
					newStack.push(sp.base, nr)
					oldStack.push(sp.base, or)
				}
				for _, rel := range tc.rels {
					for _, isDir := range []bool{false, true} {
						for i := range newRules {
							assertSingleRuleEquivalent(t, newRules[i].pattern, &newRules[i], &oldRules[i], rel, isDir)
						}
						gotRules := newRules.Match(rel, isDir)
						wantRules := legacyRulesMatch(oldRules, rel, isDir)
						if gotRules != wantRules {
							t.Fatalf("ignoreRules.Match mismatch: rel=%q isDir=%v got=%v want=%v", rel, isDir, gotRules, wantRules)
						}
						gotStack := newStack.Match(rel, isDir)
						wantStack := legacyStackMatch(oldStack, rel, isDir)
						if gotStack != wantStack {
							t.Fatalf("ruleStack.Match mismatch: rel=%q isDir=%v got=%v want=%v", rel, isDir, gotStack, wantStack)
						}
					}
				}
			})
		}
	})

	t.Run("rulestack_push_and_unwind_to_sibling", func(t *testing.T) {
		rootNew, rootOld := assertParsedRulesEqual(t, "*.log\nbuild/\n", "", ignoreLayerGit)
		subNew, subOld := assertParsedRulesEqual(t, "*.tmp\n!keep.log\n", "sub", ignoreLayerGit)
		deepNew, deepOld := assertParsedRulesEqual(t, "*.dat\n!keep.tmp\n", "sub/deep", ignoreLayerGit)
		sub2New, sub2Old := assertParsedRulesEqual(t, "*.out\n", "sub2", ignoreLayerGit)

		newStack := ruleStack{{dirRel: "", rules: rootNew}}
		oldStack := ruleStack{{dirRel: "", rules: rootOld}}

		checkStack := func(phase string, rel string, isDir bool) {
			t.Helper()
			if len(newStack) != len(oldStack) {
				t.Fatalf("%s: stack depth mismatch got=%d want=%d", phase, len(newStack), len(oldStack))
			}
			for f := range newStack {
				for i := range newStack[f].rules {
					assertSingleRuleEquivalent(t, newStack[f].rules[i].pattern, &newStack[f].rules[i], &oldStack[f].rules[i], rel, isDir)
				}
			}
			got := newStack.Match(rel, isDir)
			want := legacyStackMatch(oldStack, rel, isDir)
			if got != want {
				t.Fatalf("%s: stack Match mismatch rel=%q isDir=%v got=%v want=%v", phase, rel, isDir, got, want)
			}
		}

		// 进入 sub -> sub/deep
		newStack.unwindTo("sub")
		oldStack.unwindTo("sub")
		newStack.push("sub", subNew)
		oldStack.push("sub", subOld)
		newStack.unwindTo("sub/deep")
		oldStack.unwindTo("sub/deep")
		newStack.push("sub/deep", deepNew)
		oldStack.push("sub/deep", deepOld)

		for _, rel := range []string{"sub/deep/a.dat", "sub/deep/keep.tmp", "sub/deep/keep.log", "sub/deep/x.log", "sub/deep/build"} {
			checkStack("inside_sub_deep", rel, false)
			checkStack("inside_sub_deep", rel, true)
		}

		// 离开 sub/deep 回到兄弟目录 sub2
		newStack.unwindTo("sub2")
		oldStack.unwindTo("sub2")
		newStack.push("sub2", sub2New)
		oldStack.push("sub2", sub2Old)

		for _, rel := range []string{"sub2/a.dat", "sub2/a.tmp", "sub2/keep.log", "sub2/a.out", "sub2/build", "root.tmp", "root.log"} {
			checkStack("inside_sub2", rel, false)
			checkStack("inside_sub2", rel, true)
		}
	})

	t.Run("openace_reinclude_dir_entry_and_files", func(t *testing.T) {
		type frameSpec struct {
			dir         string
			gitData     string
			openaceData string
		}
		cases := []struct {
			name      string
			frames    []frameSpec
			checkDirs []string
			files     []string
		}{
			{
				name: "ancestor_openace_reinclude",
				frames: []frameSpec{
					{dir: "", gitData: "docs/\n", openaceData: "!docs/\n!docs/**\n"},
					{dir: "docs", gitData: "", openaceData: ""},
				},
				checkDirs: []string{"docs"},
				files:     []string{"docs/note.md", "docs/sub/guide.md"},
			},
			{
				name: "local_dir_openace_reinclude",
				frames: []frameSpec{
					{dir: "", gitData: "sub/\n", openaceData: ""},
					{dir: "sub", gitData: "", openaceData: "!keep.md\n"},
				},
				checkDirs: []string{"sub"},
				files:     []string{"sub/keep.md", "sub/drop.md"},
			},
			{
				name: "descendant_openace_reinclude",
				frames: []frameSpec{
					{dir: "", gitData: "gen/\n", openaceData: "!gen/nested/keep/**\n"},
					{dir: "gen", gitData: "", openaceData: ""},
					{dir: "gen/nested", gitData: "", openaceData: ""},
					{dir: "gen/nested/keep", gitData: "", openaceData: ""},
				},
				checkDirs: []string{"gen", "gen/nested", "gen/nested/keep"},
				files:     []string{"gen/drop.go", "gen/nested/drop.go", "gen/nested/keep/ok.go"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var newStack, oldStack ruleStack
				for idx, fr := range tc.frames {
					var nLocal, oLocal ignoreRules
					if fr.gitData != "" {
						nr, or := assertParsedRulesEqual(t, fr.gitData, fr.dir, ignoreLayerGit)
						nLocal = append(nLocal, nr...)
						oLocal = append(oLocal, or...)
					}
					if fr.openaceData != "" {
						nr, or := assertParsedRulesEqual(t, fr.openaceData, fr.dir, ignoreLayerOpenace)
						nLocal = append(nLocal, nr...)
						oLocal = append(oLocal, or...)
					}
					if idx == 0 {
						newStack = ruleStack{{dirRel: fr.dir, rules: nLocal}}
						oldStack = ruleStack{{dirRel: fr.dir, rules: oLocal}}
					} else {
						newStack.unwindTo(fr.dir)
						oldStack.unwindTo(fr.dir)
						newStack.push(fr.dir, nLocal)
						oldStack.push(fr.dir, oLocal)
					}

					for _, dir := range tc.checkDirs {
						if dir != fr.dir {
							continue
						}
						for f := range newStack {
							for i := range newStack[f].rules {
								assertSingleRuleEquivalent(t, newStack[f].rules[i].pattern, &newStack[f].rules[i], &oldStack[f].rules[i], dir, true)
							}
						}
						gotSkip := newStack.Match(dir, true) && !nLocal.hasOpenaceInclude() && !newStack.hasOpenaceDescendantInclude(dir)
						wantSkip := legacyStackMatch(oldStack, dir, true) && !oLocal.hasOpenaceInclude() && !oldStack.hasOpenaceDescendantInclude(dir)
						if gotSkip != wantSkip {
							t.Fatalf("dir entry decision mismatch for %q: gotSkip=%v wantSkip=%v", dir, gotSkip, wantSkip)
						}
					}
				}
				for _, file := range tc.files {
					for f := range newStack {
						for i := range newStack[f].rules {
							assertSingleRuleEquivalent(t, newStack[f].rules[i].pattern, &newStack[f].rules[i], &oldStack[f].rules[i], file, false)
						}
					}
					got := newStack.Match(file, false)
					want := legacyStackMatch(oldStack, file, false)
					if got != want {
						t.Fatalf("file match mismatch for %q: got=%v want=%v", file, got, want)
					}
				}
			})
		}
	})

	t.Run("parse_special_raw_inputs", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			base string
		}{
			{name: "escaped_hash", raw: `\#literal`, base: ""},
			{name: "escaped_bang", raw: `\!literal`, base: ""},
			{name: "crlf_lines", raw: "foo\r\nbar/\r\n!baz\r\n/qux\r\n", base: "sub"},
			{name: "leading_trailing_whitespace", raw: "  \t foo/bar \t \n !  /dir/  \n", base: ""},
			{name: "invalid_utf8_bytes", raw: string([]byte{0xff, 0xfe, '/', 'a', 0x80, '\n', '*', 0xff, '.', 'l', 'o', 'g', '\n', '!', 0xc3, 0x28, '/'}), base: ""},
			{name: "backslash_separator", raw: "a\\b\n/a\\b/\n!a\\b\\*.tmp\n", base: "sub"},
		}
		probePaths := []string{
			"#literal", `\#literal`, "!literal", `\!literal`,
			"sub/foo", "sub/bar", "sub/bar/x", "sub/baz", "sub/qux",
			"foo/bar", "dir", "dir/x",
			string([]byte{0xff, 0xfe, '/', 'a', 0x80}),
			string([]byte{'x', 0xff, '.', 'l', 'o', 'g'}),
			`sub/a\b`, "sub/a/b", `sub/a\b\x.tmp`,
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				newRules, oldRules := assertParsedRulesEqual(t, tc.raw, tc.base, ignoreLayerGit)
				for _, rel := range probePaths {
					for _, isDir := range []bool{false, true} {
						for i := range newRules {
							assertSingleRuleEquivalent(t, tc.raw, &newRules[i], &oldRules[i], rel, isDir)
						}
						got := newRules.Match(rel, isDir)
						want := legacyRulesMatch(oldRules, rel, isDir)
						if got != want {
							t.Fatalf("Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, rel, isDir, got, want)
						}
					}
				}
			})
		}
	})

	t.Run("required_literal_prefilter_cases", func(t *testing.T) {
		prefilterPatterns := []string{
			"node_modules",
			"*.log",
			"*.py[cod]",
			"[Dd]ebug",
			`a\*b`,
			"npm-debug.log*",
			"*a?bcd*",
			"**",
			"*",
			"docs/*.md",
			"/build*",
		}
		prefilterPaths := []string{
			// 含与不含字面段、仅目录段、仅文件名
			"node_modules",
			"pkg/node_modules/index.js",
			"pkg/other/index.js",
			"app.log",
			"dir/app.log",
			"dir.log/readme.md",
			"dir/app.txt",
			"pkg/mod.pyc",
			"pkg/mod.pyd",
			"pkg/mod.pyz",
			"pkg/.py/file.txt",
			"Debug",
			"sub/debug",
			"sub/release",
			"a*b",
			`dir/a\*b`,
			"dir/ab",
			"dir/c*d",
			"npm-debug.log",
			"dir/npm-debug.log.2",
			"dir/npm-debug.log.d/file.txt",
			"dir/other-debug.txt",
			"sub/xa1bcdz",
			"sub/bcd/a.txt",
			"sub/xa1bcz",
			"docs/guide.md",
			"docs/guide.txt",
			"build-out",
			"sub/build-out",
			// 未规范化路径
			"/",
			"a/",
			"x.log/",
			"./x.log",
		}
		for _, stem := range prefilterPatterns {
			for _, addNeg := range []bool{false, true} {
				for _, addSlash := range []bool{false, true} {
					raw := stem
					if addNeg {
						raw = "!" + raw
					}
					if addSlash {
						raw = raw + "/"
					}
					newRules, oldRules := assertParsedRulesEqual(t, raw, "", ignoreLayerGit)
					newStack := ruleStack{{dirRel: "", rules: newRules}}
					oldStack := ruleStack{{dirRel: "", rules: oldRules}}
					for _, rel := range prefilterPaths {
						for _, isDir := range []bool{false, true} {
							for i := range newRules {
								assertSingleRuleEquivalent(t, raw, &newRules[i], &oldRules[i], rel, isDir)
							}
							gotRules := newRules.Match(rel, isDir)
							wantRules := legacyRulesMatch(oldRules, rel, isDir)
							if gotRules != wantRules {
								t.Fatalf("prefilter Match mismatch: raw=%q rel=%q isDir=%v got=%v want=%v", raw, rel, isDir, gotRules, wantRules)
							}
							gotStack := newStack.Match(rel, isDir)
							wantStack := legacyStackMatch(oldStack, rel, isDir)
							if gotStack != wantStack {
								t.Fatalf("prefilter stack Match mismatch: raw=%q rel=%q isDir=%v got=%v want=%v", raw, rel, isDir, gotStack, wantStack)
							}
						}
					}
				}
			}
		}

		// 专项边界：字面段仅在目录段、仅在文件名、跨 / 出现、中文字面段、base 中含字面段但相对路径不含
		special := []struct {
			name  string
			raw   string
			base  string
			rel   string
			isDir bool
		}{
			{name: "literal_in_dir_segment_only", raw: "*.log", base: "", rel: "logs.log/readme.md", isDir: false},
			{name: "literal_in_dir_segment_dironly", raw: "*.log/", base: "", rel: "logs.log/readme.md", isDir: false},
			{name: "literal_in_filename_only", raw: "*.log", base: "", rel: "src/app.log", isDir: false},
			{name: "literal_in_filename_only_dironly", raw: "*.log/", base: "", rel: "src/app.log", isDir: false},
			{name: "literal_spans_slash_no_segment_match", raw: "*ab*", base: "", rel: "xa/by", isDir: false},
			{name: "literal_spans_slash_negated", raw: "!*ab*", base: "", rel: "xa/by", isDir: false},
			{name: "unnormalized_slash", raw: "*.log", base: "", rel: "/", isDir: true},
			{name: "unnormalized_a_slash", raw: "*a*", base: "", rel: "a/", isDir: true},
			{name: "unnormalized_xlog_slash", raw: "*.log", base: "", rel: "x.log/", isDir: false},
			{name: "unnormalized_dot_slash_xlog", raw: "*.log", base: "", rel: "./x.log", isDir: false},
			{name: "utf8_required_literal_dir_match", raw: "*文档*", base: "", rel: "说明/文档集/a.md", isDir: false},
			{name: "utf8_required_literal_dir_negated", raw: "!*文档*", base: "", rel: "说明/文档集/a.md", isDir: false},
			{name: "utf8_required_literal_miss", raw: "*文档*", base: "", rel: "说明/笔记/a.md", isDir: false},
			{name: "literal_only_in_base_not_subrel", raw: "*.log", base: "logs.log.d", rel: "logs.log.d/readme", isDir: false},
			{name: "literal_only_in_base_negated", raw: "!*.log", base: "logs.log.d", rel: "logs.log.d/readme", isDir: false},
			{name: "literal_in_base_and_subrel", raw: "*.log", base: "logs.log.d", rel: "logs.log.d/app.log", isDir: false},
		}
		for _, tc := range special {
			t.Run(tc.name, func(t *testing.T) {
				newRules, oldRules := assertParsedRulesEqual(t, tc.raw, tc.base, ignoreLayerGit)
				newStack := ruleStack{{dirRel: tc.base, rules: newRules}}
				oldStack := ruleStack{{dirRel: tc.base, rules: oldRules}}
				for i := range newRules {
					assertSingleRuleEquivalent(t, tc.raw, &newRules[i], &oldRules[i], tc.rel, tc.isDir)
				}
				gotRules := newRules.Match(tc.rel, tc.isDir)
				wantRules := legacyRulesMatch(oldRules, tc.rel, tc.isDir)
				if gotRules != wantRules {
					t.Fatalf("special Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, tc.rel, tc.isDir, gotRules, wantRules)
				}
				gotStack := newStack.Match(tc.rel, tc.isDir)
				wantStack := legacyStackMatch(oldStack, tc.rel, tc.isDir)
				if gotStack != wantStack {
					t.Fatalf("special stack Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", tc.raw, tc.base, tc.rel, tc.isDir, gotStack, wantStack)
				}
			})
		}
	})
}

func FuzzIgnoreRuleMatches(f *testing.F) {
	type seed struct {
		pattern  string
		base     string
		rel      string
		negated  bool
		dirOnly  bool
		anchored bool
		isDir    bool
	}
	seeds := []seed{
		{"node_modules", "", "a/node_modules/x.js", false, true, false, false},
		{"*.log", "", "dir/x.log", false, false, true, false},
		{"*.log", "", "x.log", false, false, true, false},
		{"a*", "", "a/x", false, false, true, false},
		{"*", "", "/", true, false, false, true},
		{"**/[", "", "sub/[", false, false, false, false},
		{"**/a[/]b", "", "x/a/b", false, false, false, false},
		{"a/**", "", "a/x", false, true, false, false},
		{"a/**", "", "a/x/f", false, true, false, false},
		{"a/**", "", "a/x", false, true, false, true},
		{"docs/**", "", "docs/a/b.md", false, false, false, false},
		{"a/**/b", "", "a/b", false, false, false, false},
		{"a/**/b", "", "a/x/y/b", false, false, false, false},
		{"[a-z].tmp", "sub", "sub/a.tmp", false, false, false, false},
		{"[^a]", "sub", "sub/b", false, false, false, false},
		{"[", "", "a/[", false, false, false, false},
		{`a\*b`, "", `a*b`, false, false, false, false},
		{`\#tag`, "", `\#tag`, false, false, false, false},
		{`foo\`, "", `foo\`, false, false, false, false},
		{`a\b`, "pkg", `pkg/a\b`, false, false, false, false},
		{"中文/*.文档", "", "中文/测试.文档", false, false, false, false},
		{"my file", "a/b", "a/b/my file/c", false, true, false, false},
		{"very_long_path_pattern_over_thirty_two_bytes/sub", "", "very_long_path_pattern_over_thirty_two_bytes/sub/file.go", false, false, false, false},
		{"x", "pkg", "pkg2/x", false, false, false, false},
		{"x", "pkg", "pkg", false, false, false, true},
		{"a/b", "", "a//b", false, false, false, false},
		{"a", "", "/a//", false, false, false, false},
		{"a", "", "./a", false, false, false, false},
		{string([]byte{0xff, 'a'}), "", string([]byte{0xff, 'a'}), false, false, false, false},
		// 预筛相关种子
		{"*.py[cod]", "", "pkg/app.pyc", false, false, false, false},
		{"*.py[cod]", "", "pkg/app.pyz", false, false, false, false},
		{"[Dd]ebug*", "", "dir/Debug.log", false, false, false, false},
		{"npm-debug.log*", "", "web/npm-debug.log.1", false, false, false, false},
		{"*a?bcd*", "", "sub/xa1bcdz", false, false, false, false},
		{"*ab*", "", "xa/by", false, false, false, false},
		{"*文档*", "", "说明/文档集/a.md", false, false, false, false},
		{"*.log", "logs.log.d", "logs.log.d/readme", false, false, false, false},
		{".env.*", "", "app/.env.local", true, false, false, false},
	}
	for _, s := range seeds {
		f.Add(s.pattern, s.base, s.rel, s.negated, s.dirOnly, s.anchored, s.isDir)
	}

	f.Fuzz(func(t *testing.T, pattern, base, rel string, negated, dirOnly, anchored, isDir bool) {
		raw := pattern
		if anchored {
			raw = "/" + raw
		}
		if dirOnly {
			raw = raw + "/"
		}
		if negated {
			raw = "!" + raw
		}
		newRules, oldRules := assertParsedRulesEqual(t, raw, base, ignoreLayerGit)
		for i := range newRules {
			assertSingleRuleEquivalent(t, raw, &newRules[i], &oldRules[i], rel, isDir)
		}
		gotRules := newRules.Match(rel, isDir)
		wantRules := legacyRulesMatch(oldRules, rel, isDir)
		if gotRules != wantRules {
			t.Fatalf("fuzz ignoreRules.Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", raw, base, rel, isDir, gotRules, wantRules)
		}
		newStack := ruleStack{{dirRel: "", rules: newRules}}
		oldStack := ruleStack{{dirRel: "", rules: oldRules}}
		gotStack := newStack.Match(rel, isDir)
		wantStack := legacyStackMatch(oldStack, rel, isDir)
		if gotStack != wantStack {
			t.Fatalf("fuzz ruleStack.Match mismatch: raw=%q base=%q rel=%q isDir=%v got=%v want=%v", raw, base, rel, isDir, gotStack, wantStack)
		}
	})
}

func TestParseIgnoreRulesPrecompiledFields(t *testing.T) {
	cases := []struct {
		name                string
		raw                 string
		base                string
		wantPathPattern     bool
		wantDoubleStar      bool
		wantLiteral         bool
		wantSegments        []string
		wantBasePrefix      string
		wantRequiredLiteral string
	}{
		{
			name:                "literal_dir_root",
			raw:                 "node_modules/",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         true,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "node_modules",
		},
		{
			name:                "literal_with_base",
			raw:                 "node_modules",
			base:                "sub",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         true,
			wantSegments:        nil,
			wantBasePrefix:      "sub/",
			wantRequiredLiteral: "node_modules",
		},
		{
			name:                "anchored_literal",
			raw:                 "/dist",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         true,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "anchored_prefix_wildcard",
			raw:                 "/build*",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "path_literal_with_nested_base",
			raw:                 "docs/build",
			base:                "a/b",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         true,
			wantSegments:        nil,
			wantBasePrefix:      "a/b/",
			wantRequiredLiteral: "",
		},
		{
			name:                "path_wildcard_no_required_literal",
			raw:                 "docs/*.md",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "suffix_wildcard",
			raw:                 "*.log",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: ".log",
		},
		{
			name:                "suffix_wildcard_with_charclass",
			raw:                 "*.py[cod]",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: ".py",
		},
		{
			name:                "leading_charclass_empty_required",
			raw:                 "[Dd]ebug",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "prefix_wildcard_npm_debug",
			raw:                 "npm-debug.log*",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "npm-debug.log",
		},
		{
			name:                "longest_literal_segment",
			raw:                 "*a?bcd*",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "bcd",
		},
		{
			name:                "equal_length_picks_earlier",
			raw:                 "*ab?cd*",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "ab",
		},
		{
			name:                "bare_star",
			raw:                 "*",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "anchored_suffix_wildcard",
			raw:                 "/*.log",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "question_wildcard",
			raw:                 "file_?.txt",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "file_",
		},
		{
			name:                "char_class",
			raw:                 "[abc]",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "unclosed_bracket",
			raw:                 "[",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "escaped_star_not_literal",
			raw:                 `a\*b`,
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "a",
		},
		{
			name:                "escaped_hash_not_literal",
			raw:                 `\#tag`,
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "trailing_double_star",
			raw:                 "docs/**",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      true,
			wantLiteral:         false,
			wantSegments:        []string{"docs", "**"},
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "middle_double_star_with_base",
			raw:                 "a/**/b",
			base:                "pkg",
			wantPathPattern:     true,
			wantDoubleStar:      true,
			wantLiteral:         false,
			wantSegments:        []string{"a", "**", "b"},
			wantBasePrefix:      "pkg/",
			wantRequiredLiteral: "",
		},
		{
			name:                "bare_double_star",
			raw:                 "**",
			base:                "",
			wantPathPattern:     false,
			wantDoubleStar:      true,
			wantLiteral:         false,
			wantSegments:        []string{"**"},
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "double_star_substring_not_segment",
			raw:                 "a/**b",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         false,
			wantSegments:        nil,
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "double_star_with_slash_in_charclass",
			raw:                 "**/a[/]b",
			base:                "",
			wantPathPattern:     true,
			wantDoubleStar:      true,
			wantLiteral:         false,
			wantSegments:        []string{"**", "a[", "]b"},
			wantBasePrefix:      "",
			wantRequiredLiteral: "",
		},
		{
			name:                "utf8_path_literal",
			raw:                 "中文/测试.txt",
			base:                "子目录",
			wantPathPattern:     true,
			wantDoubleStar:      false,
			wantLiteral:         true,
			wantSegments:        nil,
			wantBasePrefix:      "子目录/",
			wantRequiredLiteral: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules, _ := assertParsedRulesEqual(t, tc.raw, tc.base, ignoreLayerGit)
			if len(rules) != 1 {
				t.Fatalf("expected 1 rule for %q, got %d", tc.raw, len(rules))
			}
			r := rules[0]
			if r.pathPattern != tc.wantPathPattern {
				t.Errorf("pathPattern: got=%v want=%v", r.pathPattern, tc.wantPathPattern)
			}
			if r.doubleStar != tc.wantDoubleStar {
				t.Errorf("doubleStar: got=%v want=%v", r.doubleStar, tc.wantDoubleStar)
			}
			if r.literal != tc.wantLiteral {
				t.Errorf("literal: got=%v want=%v", r.literal, tc.wantLiteral)
			}
			if r.basePrefix != tc.wantBasePrefix {
				t.Errorf("basePrefix: got=%q want=%q", r.basePrefix, tc.wantBasePrefix)
			}
			if r.requiredLiteral != tc.wantRequiredLiteral {
				t.Errorf("requiredLiteral: got=%q want=%q", r.requiredLiteral, tc.wantRequiredLiteral)
			}
			if len(r.segments) != len(tc.wantSegments) {
				t.Errorf("segments len: got=%v want=%v", r.segments, tc.wantSegments)
			} else {
				for i := range r.segments {
					if r.segments[i] != tc.wantSegments[i] {
						t.Errorf("segments[%d]: got=%q want=%q", i, r.segments[i], tc.wantSegments[i])
					}
				}
			}
		})
	}
}

// TestIgnoreMatchReviewCases 覆盖五组容易被求值短路与字面片段预筛写错的情况：
// 重复规则与否定规则交替、目录规则对普通文件、字面片段含多字节与非法 UTF-8 及
// 字符类之外的标点、写错的模式与转义、否定的通配规则直接作用于未规范化路径。
// 每组都同时比较单条规则与规则集的新旧结果。
func TestIgnoreMatchReviewCases(t *testing.T) {
	compare := func(t *testing.T, raw string, base string, rels []string) {
		t.Helper()
		newRules, oldRules := assertParsedRulesEqual(t, raw, base, ignoreLayerGit)
		for _, rel := range rels {
			for _, isDir := range []bool{false, true} {
				for i := range newRules {
					assertSingleRuleEquivalent(t, raw, &newRules[i], &oldRules[i], rel, isDir)
				}
				if got, want := newRules.Match(rel, isDir), legacyRulesMatch(oldRules, rel, isDir); got != want {
					t.Fatalf("Match 不一致: raw=%q base=%q rel=%q isDir=%v 现行=%v 基线=%v", raw, base, rel, isDir, got, want)
				}
			}
		}
	}

	t.Run("同层重复规则与否定规则交替，子层有无 openace 重新收录", func(t *testing.T) {
		rootRaw := "a\na\n!a\na\n"
		newRoot, oldRoot := assertParsedRulesEqual(t, rootRaw, "", ignoreLayerGit)
		for _, childRaw := range []string{"", "!a\n"} {
			newChild, oldChild := assertParsedRulesEqual(t, childRaw, "sub", ignoreLayerOpenace)
			newStack := ruleStack{{dirRel: "", rules: newRoot}, {dirRel: "sub", rules: newChild}}
			oldStack := ruleStack{{dirRel: "", rules: oldRoot}, {dirRel: "sub", rules: oldChild}}
			for _, rel := range []string{"sub/a", "sub/a/b", "sub/x/a", "sub", "a", "b"} {
				for _, isDir := range []bool{false, true} {
					if got, want := newStack.Match(rel, isDir), legacyStackMatch(oldStack, rel, isDir); got != want {
						t.Fatalf("规则栈判定不一致: 子层=%q rel=%q isDir=%v 现行=%v 基线=%v", childRaw, rel, isDir, got, want)
					}
				}
			}
		}
		compare(t, rootRaw, "", []string{"a", "sub/a", "a/b", "b"})
	})

	t.Run("目录规则对普通文件", func(t *testing.T) {
		compare(t, "cache/", "", []string{"x/cache", "cache/x", "cache/", "xcache/f", "cache", "x/cache/y"})
	})

	t.Run("字面片段含多字节、非法 UTF-8 与类外标点", func(t *testing.T) {
		compare(t, "*中\xff]-^ !?", "", []string{"x中\xff]-^ !界", "x中\xff]-^ !\xfe", "x中\xff]-^ !", "d/x中\xff]-^ !界", "x中]-^ !界"})
	})

	t.Run("写错的模式与转义", func(t *testing.T) {
		compare(t, "*ab[", "", []string{"*ab[", "xab[", "d/*ab[", "ab", "xab"})
		compare(t, `*a\*`, "", []string{"xa*", "a*", "d/xa*", "xab", `xa\*`})
	})

	t.Run("否定的通配规则直接作用于未规范化路径", func(t *testing.T) {
		compare(t, "!a*", "", []string{"/", "a/", "//", "a//b", "./a", "a", "b/a"})
		compare(t, "!**", "", []string{"/", "a/", "//", "a//b", "./a", "a", "b/a"})
	})
}
