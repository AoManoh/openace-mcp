package workspace

import (
	pathpkg "path"
	"path/filepath"
	"strings"
)

// 本文件保留规则预编译之前（提交 3a9275a）syncer.go 里的忽略规则解析与判定函数，
// 只改名为 legacy… 包级函数并同步改了函数体内的相互调用，只读写 ignoreRule 的
// 六个原有字段。对照测试用它核对现行实现对任何规则与路径的判定结果没有变化；
// 函数体不要修改，否则对照失去参照。

func legacyParseIgnoreRulesWithBase(data string, base string, layer ignoreLayer) ignoreRules {
	var rules ignoreRules
	base = filepath.ToSlash(filepath.Clean(base))
	if base == "." {
		base = ""
	}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		negated := strings.HasPrefix(line, "!")
		if negated {
			line = strings.TrimSpace(strings.TrimPrefix(line, "!"))
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		anchored := strings.HasPrefix(line, "/")
		line = strings.TrimPrefix(line, "/")
		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")
		line = filepath.ToSlash(filepath.Clean(line))
		line = strings.TrimPrefix(line, "./")
		if line == "" || line == "." {
			continue
		}
		rules = append(rules, ignoreRule{
			pattern:  line,
			base:     base,
			layer:    layer,
			negated:  negated,
			dirOnly:  dirOnly,
			anchored: anchored,
		})
	}
	return rules
}

func legacyStackMatch(s ruleStack, rel string, isDir bool) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" {
		return false
	}
	ignored := false
	for _, frame := range s {
		for _, rule := range frame.rules {
			if rule.layer != ignoreLayerOpenace && legacyRuleMatches(rule, rel, isDir) {
				ignored = !rule.negated
			}
		}
	}
	for _, frame := range s {
		for _, rule := range frame.rules {
			if rule.layer == ignoreLayerOpenace && legacyRuleMatches(rule, rel, isDir) {
				ignored = !rule.negated
			}
		}
	}
	return ignored
}

func legacyRulesMatch(rules ignoreRules, rel string, isDir bool) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" {
		return false
	}
	ignored := false
	for _, rule := range rules {
		if rule.layer != ignoreLayerOpenace && legacyRuleMatches(rule, rel, isDir) {
			ignored = !rule.negated
		}
	}
	for _, rule := range rules {
		if rule.layer == ignoreLayerOpenace && legacyRuleMatches(rule, rel, isDir) {
			ignored = !rule.negated
		}
	}
	return ignored
}

func legacyRuleMatches(rule ignoreRule, rel string, isDir bool) bool {
	rel, ok := legacyRelForBase(rule, rel)
	if !ok || rel == "" {
		return false
	}
	if rule.dirOnly && rule.negated && !isDir {
		return false
	}
	pattern := rule.pattern
	if strings.Contains(pattern, "/") || rule.anchored {
		if legacyMatchPath(pattern, rel) {
			if !rule.dirOnly || isDir {
				return true
			}
			// rel 是普通文件且规则只匹配目录:文件本身不命中;但其
			// 某个祖先目录命中该模式时(a/** 类通配才可能),按"目录
			// 被忽略则内容整体被忽略"的包含语义仍命中。此分支仅非
			// 否定规则可达(否定 + dirOnly + 文件已在上方提前返回)。
			for i := len(rel) - 1; i > 0; i-- {
				if rel[i] == '/' && legacyMatchPath(pattern, rel[:i]) {
					return true
				}
			}
			return false
		}
		return !rule.negated && legacyHasPathPrefix(rel, pattern)
	}
	if rule.negated {
		return legacyMatchPath(pattern, pathpkg.Base(rel))
	}
	segments := strings.Split(rel, "/")
	for i, segment := range segments {
		if !legacyMatchPath(pattern, segment) {
			continue
		}
		// dirOnly 规则命中最终段且该条目为普通文件时不命中;非最终段
		// 命中意味着 rel 位于同名目录之内,属包含语义,始终命中。
		if rule.dirOnly && !isDir && i == len(segments)-1 {
			continue
		}
		return true
	}
	return false
}

func legacyRelForBase(rule ignoreRule, rel string) (string, bool) {
	if rule.base == "" {
		return rel, true
	}
	if rel == rule.base {
		return "", false
	}
	prefix := rule.base + "/"
	if !strings.HasPrefix(rel, prefix) {
		return "", false
	}
	return strings.TrimPrefix(rel, prefix), true
}

func legacyMatchPath(pattern string, value string) bool {
	if legacyHasDoubleStarSegment(pattern) && legacyMatchPathSegments(strings.Split(pattern, "/"), strings.Split(value, "/")) {
		return true
	}
	if ok, err := pathpkg.Match(pattern, value); err == nil && ok {
		return true
	}
	return pattern == value
}

func legacyHasDoubleStarSegment(pattern string) bool {
	for _, segment := range strings.Split(pattern, "/") {
		if segment == "**" {
			return true
		}
	}
	return false
}

func legacyMatchPathSegments(patterns []string, values []string) bool {
	if len(patterns) == 0 {
		return len(values) == 0
	}
	if patterns[0] == "**" {
		// 尾随 ** 须消费 ≥1 段(D6 差分审计,git 语义):`docs/**` 匹配
		// docs 内的一切但不匹配 docs 目录本身——否则目录被判忽略触发
		// 剪枝,git 层 `!docs/keep.md` 类 re-include 永无机会(git 的
		// "父目录被排除则不可 re-include"规则只对显式排除目录成立)。
		// 中段 ** 保持零段匹配(`a/**/b` 匹配 `a/b`,与 git 一致)。
		if len(patterns) == 1 {
			return len(values) >= 1
		}
		if legacyMatchPathSegments(patterns[1:], values) {
			return true
		}
		for i := range values {
			if legacyMatchPathSegments(patterns[1:], values[i+1:]) {
				return true
			}
		}
		return false
	}
	if len(values) == 0 {
		return false
	}
	if ok, err := pathpkg.Match(patterns[0], values[0]); (err == nil && ok) || patterns[0] == values[0] {
		return legacyMatchPathSegments(patterns[1:], values[1:])
	}
	return false
}

func legacyHasPathPrefix(rel string, prefix string) bool {
	return rel == prefix || strings.HasPrefix(rel, prefix+"/")
}
