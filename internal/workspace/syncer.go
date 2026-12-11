package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AoManoh/openace-mcp/internal/engine"
	"github.com/AoManoh/openace-mcp/internal/pathutil"
)

const defaultMaxFileBytes = 1 << 20

// defaultMaxTextFileBytes 是"纯文本超限带"的上限(2026-08-10 用户批准):
// (maxFileBytes, maxTextFileBytes] 区间内通过二进制/UTF-8 门禁的文件照常
// 索引,不再整篇静默跳过——R02 证据:OTel CHANGELOG.md(1.109MB)单文件占
// decision top10 miss 的 15.7%。二进制文件与更大的文件维持跳过;上限存在
// 的理由不变:限制单文件读入内存与嵌入成本的上界。
const defaultMaxTextFileBytes = 4 << 20

type fileBlob struct {
	AbsPath  string
	RelPath  string
	BlobName string
	Size     int64
}

func scan(ctx context.Context, root string) ([]fileBlob, error) {
	return scanWithCache(ctx, root, nil)
}

// scanWithCache 带 stat 短路缓存的扫描(T11):size+mtime 命中即复用
// blobName,跳过读内容与哈希;racy 窗口与删除清理见 StatCache。
// cache 为 nil 时行为与历史 scan 逐字节一致。
func scanWithCache(ctx context.Context, root string, cache *StatCache) ([]fileBlob, error) {
	files, _, err := scanWithCacheStats(ctx, root, cache)
	return files, err
}

// ScanStats 是扫描期的跳过统计(K6 口径:跳过必须如实计数,不静默吞);
// 经 FileAssetSource.LoadWithStats 上抛,localengine 状态面如实上报。
type ScanStats struct {
	// PermissionSkippedFiles 是因 fs.ErrPermission 被跳过的文件条目数。
	PermissionSkippedFiles int
	// OversizeSkippedFiles 是因超过文本上限(maxTextFileBytes)被跳过的
	// 文件条目数(2026-08-10 大文件修复配套;二进制跳过不计入)。
	OversizeSkippedFiles int
}

// scanFileSkipDisposition 分类扫描期"单文件条目"的读取/stat 错误(M1):
//   - fs.ErrNotExist:ReadDir 与 stat/read 之间文件消失(TOCTOU——
//     构建产物、编辑器临时文件),跳过该文件,留待下次 sync 收敛;
//   - fs.ErrPermission:无读权限文件,跳过并计入 skipped 统计;
//   - 其余(IO 故障、ctx 取消等)保持致命。
//
// 根路径本身与目录级错误不经此函数分类,始终致命(根不可用意味着
// 结果集不可信,目录级错误意味着子树整体缺失,静默继续会产出
// 系统性残缺的索引)。
func scanFileSkipDisposition(err error) (skip bool, permission bool) {
	switch {
	case err == nil:
		return false, false
	case errors.Is(err, fs.ErrNotExist):
		return true, false
	case errors.Is(err, fs.ErrPermission):
		return true, true
	default:
		return false, false
	}
}

// scanProgressEvery 是扫描期进度回报粒度(P-gray-01:大仓首扫增量上报,
// 避免状态面长期 files=0 被误判卡死;500 在 5 万文件仓上约百次回调,开销可忽略)。
const scanProgressEvery = 500

func scanWithCacheStats(ctx context.Context, root string, cache *StatCache) ([]fileBlob, ScanStats, error) {
	return scanWithProgress(ctx, root, cache, nil)
}

// scanWithProgress 同 scanWithCacheStats,progress 非 nil 时每收录
// scanProgressEvery 个文件回调一次(单调递增,不含最终值语义——完成数
// 由调用方在扫描结束后以全量覆盖)。
func scanWithProgress(ctx context.Context, root string, cache *StatCache, progress func(int)) ([]fileBlob, ScanStats, error) {
	var stats ScanStats
	root, err := resolveScanRoot(root)
	if err != nil {
		return nil, stats, err
	}
	maxBytes := int64(maxFileBytes())
	textMaxBytes := int64(maxTextFileBytes())
	// admitBytes 是当前上限下能收录的最大文件（readIndexableContent 按两个上限中
	// 较大的一个判超限，内容门禁与大小无关）。stat 缓存命中只说明内容没变，收录与否
	// 还要按当前上限判定：上限来自进程环境变量，同一进程里不变，但 stat 快照跨重启
	// 装入，重启时调小了上限，旧条目照样命中。
	admitBytes := max(maxBytes, textMaxBytes)
	// F6 扫描器债修复:ignore 规则按目录栈管理,而非在整个 walk 期单调
	// 累积——旧实现里已完成兄弟子树的规则(经 base 检查必然空转)仍被
	// 每个后续文件逐条求值,大仓深处一次 Match 扫上千条规则(sealed
	// openace 活树 1,088 规则的 SIGQUIT 栈证据)。栈语义与累积语义逐位
	// 等价:base 约束保证非祖先目录的规则永不匹配当前路径,弹出它们
	// 不改变任何判定;规则求值序(外层先、同层后到者胜)保持不变。
	stack := ruleStack{{dirRel: "", rules: loadIgnoreRules(root)}}
	var files []fileBlob
	scanStart := time.Now()
	seen := make(map[string]bool)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			// 此处的 err 只来自根的 Lstat 与目录的 ReadDir(WalkDir 契约,
			// 文件条目的 stat 是惰性的),按 M1 裁决保持致命。
			return err
		}
		name := d.Name()
		rel := ""
		if path != root {
			var relErr error
			rel, relErr = filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
		}
		if d.IsDir() {
			if path != root {
				return enterScanDir(&stack, path, rel, name)
			}
			return nil
		}
		if rel == "" {
			rel = name
		}
		stack.unwindTo(rel)
		if shouldAlwaysSkipFile(rel, name) || stack.Match(rel, false) {
			return nil
		}
		if d.Type()&fs.ModeType != 0 {
			return nil
		}
		report := func() {
			if progress != nil && len(files)%scanProgressEvery == 0 {
				progress(len(files))
			}
		}
		if cache != nil {
			if info, infoErr := d.Info(); infoErr == nil {
				key := statKeyOf(info)
				// 超过 admitBytes 的文件不走命中，交给 readScanBlob 按超限跳过并计数
				// （它先看 stat 大小，不读内容）。
				if info.Size() <= admitBytes {
					if hit, ok := cache.lookup(rel, key, scanStart); ok {
						seen[rel] = true
						files = append(files, fileBlob{AbsPath: path, RelPath: rel, BlobName: hit, Size: info.Size()})
						report()
						return nil
					}
				}
				content, ok, err := readScanBlob(ctx, path, maxBytes, textMaxBytes, &stats)
				if err != nil || !ok {
					return err
				}
				name := blobName(rel, content)
				cache.store(rel, key, name, scanStart)
				seen[rel] = true
				files = append(files, fileBlob{AbsPath: path, RelPath: rel, BlobName: name, Size: int64(len(content))})
				report()
				return nil
			}
		}
		content, ok, err := readScanBlob(ctx, path, maxBytes, textMaxBytes, &stats)
		if err != nil || !ok {
			return err
		}
		files = append(files, fileBlob{
			AbsPath:  path,
			RelPath:  rel,
			BlobName: blobName(rel, content),
			Size:     int64(len(content)),
		})
		report()
		return nil
	})
	if cache != nil && err == nil {
		cache.prune(seen)
	}
	if err != nil {
		return nil, stats, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })
	return files, stats, nil
}

// resolveScanRoot 校验并规范化扫描根。H2 第二层防御(第一层是
// pathutil.ResolveWorkspaceRoot 的 EvalSymlinks;此处兜住旧 state 文件里
// 的 canonical_path、直接调用 scan 的路径):根必须解析为一个存在的目录,
// 否则显式报错——与"根不存在时 WalkDir 报错"的行为对齐,禁止把根当
// 单文件收录或静默返回空集。根的叶组件为 symlink→目录时,WalkDir 对根
// 用 Lstat 会把它当"非常规文件"跳过并成功返回空集(H2 机理);解析到
// 真实目录再走,中间组件的 symlink 由内核路径解析处理,不受影响。
func resolveScanRoot(root string) (string, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		// P7:根不存在/不可达是调用方传错目录的典型形态,打请求类
		// 标记(daemon 面映射 400 而非 502)。
		return "", engine.AsInvalidRequest(fmt.Errorf("workspace root is not accessible: %w", err))
	}
	if !rootInfo.IsDir() {
		return "", engine.AsInvalidRequest(fmt.Errorf("workspace root is not a directory: %s", root))
	}
	if lst, lerr := os.Lstat(root); lerr == nil && lst.Mode()&fs.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(root)
		if rerr != nil {
			return "", fmt.Errorf("resolve workspace root symlink: %w", rerr)
		}
		root = resolved
	}
	return root, nil
}

// enterScanDir 处理 walk 的目录条目:维护 F6 规则栈并做跳过判定,
// 返回 filepath.SkipDir 或 nil(判定语义与规则求值序不变)。
func enterScanDir(stack *ruleStack, path string, rel string, name string) error {
	if shouldAlwaysSkipDir(name) {
		return filepath.SkipDir
	}
	stack.unwindTo(rel)
	localRules := loadIgnoreRulesForDir(path, rel)
	stack.push(rel, localRules)
	if stack.Match(rel, true) && !localRules.hasOpenaceInclude() && !stack.hasOpenaceDescendantInclude(rel) {
		return filepath.SkipDir
	}
	return nil
}

// readScanBlob 读取单文件可索引内容并归置 M1 跳过语义:ok=false 表示
// 该文件跳过(不可索引内容,或 TOCTOU/权限错误——权限跳过计入 stats),
// err 仅在致命时非 nil(中止整次扫描)。超限跳过按 K6 口径计数。
func readScanBlob(ctx context.Context, path string, maxBytes int64, textMaxBytes int64, stats *ScanStats) ([]byte, bool, error) {
	content, ok, oversize, err := readIndexableContent(ctx, path, maxBytes, textMaxBytes)
	if err != nil {
		// M1:单文件 TOCTOU/权限错误只跳过该文件,不中止整次扫描。
		if skip, denied := scanFileSkipDisposition(err); skip {
			if denied {
				stats.PermissionSkippedFiles++
			}
			return nil, false, nil
		}
		return nil, false, err
	}
	if !ok {
		if oversize {
			stats.OversizeSkippedFiles++
		}
		return nil, false, nil
	}
	return content, true, nil
}

func maxFileBytes() int {
	return positiveIntEnv("OPENACE_MAX_FILE_BYTES", defaultMaxFileBytes)
}

// maxTextFileBytes 是纯文本文件的独立大小上限(≥ maxFileBytes;配置到
// 等于通用上限即关闭超限文本带,回到历史行为)。
func maxTextFileBytes() int {
	value := positiveIntEnv("OPENACE_MAX_TEXT_FILE_BYTES", defaultMaxTextFileBytes)
	if general := maxFileBytes(); value < general {
		return general
	}
	return value
}

func positiveIntEnv(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func shouldAlwaysSkipDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".jj":
		return true
	default:
		return false
	}
}

func shouldAlwaysSkipFile(rel string, name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	rel = strings.ToLower(filepath.ToSlash(rel))
	if strings.HasPrefix(name, ".env") {
		return true
	}
	// git worktree 与 submodule 的根目录下 .git 是文件，只有一行指向仓库元数据的
	// gitdir 路径，与 .git 目录一样不进索引：内容对检索没有用，却会出现在结果里。
	if name == ".git" {
		return true
	}
	switch name {
	case ".npmrc", ".pypirc", ".netrc", ".git-credentials", ".dockercfg", "session.json", "credentials", "credentials.json", "service-account.json", "token", "tokens.json", "secret.json", "secrets.json", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519":
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".kdb", ".crt", ".cer", ".der", ".csr", ".p7b", ".p7c":
		return true
	}
	return false
}

// readIndexableContent 读取单文件可索引内容。textMaxBytes(≥ maxBytes)是
// 纯文本超限带上限:大小在 (maxBytes, textMaxBytes] 的文件必须通过二进制/
// UTF-8 门禁才收录(2026-08-10 大文件修复);超过 textMaxBytes 一律跳过并以
// oversize=true 标记(供 K6 计数;二进制跳过不算 oversize)。
func readIndexableContent(ctx context.Context, path string, maxBytes int64, textMaxBytes int64) ([]byte, bool, bool, error) {
	if textMaxBytes < maxBytes {
		textMaxBytes = maxBytes
	}
	if err := ctx.Err(); err != nil {
		return nil, false, false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, false, false, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, false, false, nil
	}
	if info.Size() > textMaxBytes {
		return nil, false, true, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, false, err
	}
	// L2:stat 与读取之间存在 TOCTOU 窗口——文件可能已被替换为超限
	// 大文件,os.ReadFile 会无界整读入内存。读取按 textMaxBytes+1 设上界,
	// 读满上界即证明实际内容超限,按既有 oversize 跳过口径处理
	// (与上方 stat 期 size > textMaxBytes 的处置一致:ok=false, err=nil)。
	f, err := os.Open(path)
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, textMaxBytes+1))
	if err != nil {
		return nil, false, false, err
	}
	if int64(len(content)) > textMaxBytes {
		return nil, false, true, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, false, err
	}
	if looksBinary(content) || !utf8.Valid(content) {
		return nil, false, false, nil
	}
	// 纯空白/空文件剔除(T1-churn,2026-08-14):此类内容 chunker 必然零
	// 产出(splitLines/splitTreeSitter 对 TrimSpace=="" 一律 nil),进资产
	// 集只会造成"扫描见之、manifest 无之"的永真 assetsChanged——每次
	// sync 都判变更、每次都重建发版(gradle 真实仓 1 字节换行文件实证,
	// docs/tasks/T1)。资产集与 manifest 必须同一可索引口径;内容→空白
	// 的既有文件在下一次扫描按"消失"走删除/tombstone 语义(与
	// whitespace-wipe 测试族行为一致)。
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, false, false, nil
	}
	return content, true, false, nil
}

type ignoreRules []ignoreRule

type ignoreRule struct {
	pattern  string
	base     string
	layer    ignoreLayer
	negated  bool
	dirOnly  bool
	anchored bool

	// 以下预计算字段由 parseIgnoreRulesWithBase 在构造规则时一次填好，
	// 将与路径无关的切分、通配判定与前缀拼接移出热路径，不改变六个原有字段的语义。
	pathPattern     bool
	doubleStar      bool
	literal         bool
	segments        []string
	basePrefix      string
	requiredLiteral string
}

type ignoreLayer int

const (
	ignoreLayerDefault ignoreLayer = iota
	ignoreLayerGit
	ignoreLayerOpenace
)

const defaultIgnoreRuleData = `
node_modules/
.next/
dist/
build/
target/
.cache/
.venv/
venv/
__pycache__/
.pytest_cache/
.ruff_cache/
.mypy_cache/
.idea/
.vscode/
coverage/
tmp/
.turbo/
.parcel-cache/
.pnpm-store/
`

func loadIgnoreRules(root string) ignoreRules {
	rules := parseIgnoreRulesWithBase(defaultIgnoreRuleData, "", ignoreLayerDefault)
	return append(rules, loadIgnoreRulesForDir(root, "")...)
}

func loadIgnoreRulesForDir(dir string, base string) ignoreRules {
	var rules ignoreRules
	for _, spec := range []struct {
		name  string
		layer ignoreLayer
	}{
		{name: ".gitignore", layer: ignoreLayerGit},
		{name: ".ignore", layer: ignoreLayerGit},
		// .openaceignore 是唯一 include 层文件(方案⑤,2026-08-02;
		// 2026-08-10 用户批示移除 augment 全部引用,.augmentignore 兼容
		// 别名退役):可 ! re-include gitignored,hard deny 不可覆盖。
		{name: ".openaceignore", layer: ignoreLayerOpenace},
	} {
		data, err := os.ReadFile(filepath.Join(dir, spec.name))
		if err != nil {
			continue
		}
		rules = append(rules, parseIgnoreRulesWithBase(string(data), base, spec.layer)...)
	}
	return rules
}

func parseIgnoreRulesWithBase(data string, base string, layer ignoreLayer) ignoreRules {
	var rules ignoreRules
	base = filepath.ToSlash(filepath.Clean(base))
	if base == "." {
		base = ""
	}
	basePrefix := ""
	if base != "" {
		basePrefix = base + "/"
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
		// path.Match 仅将 * ? [ \ 视为通配或转义元字符；不含这四种字符时
		// doubleStar 必为假，且 path.Match(pattern, value) 与字面相等等价。
		literal := !strings.ContainsAny(line, `*?[\`)
		pathPattern := strings.Contains(line, "/") || anchored
		var doubleStar bool
		var segments []string
		if !literal && strings.Contains(line, "**") {
			parts := strings.Split(line, "/")
			for _, seg := range parts {
				if seg == "**" {
					doubleStar = true
					segments = parts
					break
				}
			}
		}
		var requiredLiteral string
		if !pathPattern {
			if literal {
				requiredLiteral = line
			} else {
				requiredLiteral = extractRequiredLiteral(line)
			}
		}
		rules = append(rules, ignoreRule{
			pattern:         line,
			base:            base,
			layer:           layer,
			negated:         negated,
			dirOnly:         dirOnly,
			anchored:        anchored,
			pathPattern:     pathPattern,
			doubleStar:      doubleStar,
			literal:         literal,
			segments:        segments,
			basePrefix:      basePrefix,
			requiredLiteral: requiredLiteral,
		})
	}
	return rules
}

// extractRequiredLiteral 提取单段模式命中所必需的最长连续字面片段（长度相同取靠前者）。
// 只扫描首个 '[' 或 '\' 之前的前缀并按 '*'、'?' 切分：该前缀内不含字符类与转义，
// 连续非通配字节在 pathpkg.Match 与字面相等两条路径下都必须原样出现在命中段中。
func extractRequiredLiteral(pattern string) string {
	end := len(pattern)
	if i := strings.IndexAny(pattern, `[\`); i >= 0 {
		end = i
	}
	prefix := pattern[:end]
	best := ""
	start := 0
	for i := 0; i <= len(prefix); i++ {
		if i == len(prefix) || prefix[i] == '*' || prefix[i] == '?' {
			if i-start > len(best) {
				best = prefix[start:i]
			}
			start = i + 1
		}
	}
	return best
}

// ruleFrame 是目录栈上的一层规则(dirRel="" 为根帧:内置默认 + 根级
// ignore 文件,永不弹出)。
type ruleFrame struct {
	dirRel string
	rules  ignoreRules
}

// ruleStack 按祖先链维护活动规则(F6 修复):Match/hasOpenaceDescendantInclude
// 只遍历当前路径祖先目录贡献的规则,与历史"全量累积"判定逐位等价
// (非祖先规则受 base 约束必然不匹配),复杂度从 O(仓内全部规则) 降到
// O(祖先链规则)。
type ruleStack []ruleFrame

// push 压入新目录帧(空规则也压,保证 unwind 语义均匀)。
func (s *ruleStack) push(dirRel string, rules ignoreRules) {
	*s = append(*s, ruleFrame{dirRel: dirRel, rules: rules})
}

// unwindTo 弹出所有不是 rel 祖先的帧(WalkDir 为 DFS 字典序,离开子树
// 后首个非子树条目触发弹出)。根帧永驻。
func (s *ruleStack) unwindTo(rel string) {
	for len(*s) > 1 {
		top := (*s)[len(*s)-1]
		if rel == top.dirRel || strings.HasPrefix(rel, top.dirRel+"/") {
			return
		}
		*s = (*s)[:len(*s)-1]
	}
}

// Match 语义与 ignoreRules.Match 一致:先非 include 层后 include 层,
// 同层内后加载(更深目录)者胜;帧序即加载序。
// 按下标取规则指针调用匹配方法，避免每条规则在热路径上值拷贝结构体；
// 当 ignored 已等于 !rule.negated 时该条规则即使命中也不会改变结果，可跳过求值。
func (s ruleStack) Match(rel string, isDir bool) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" {
		return false
	}
	ignored := false
	hasOpenace := false
	for fi := range s {
		rules := s[fi].rules
		for ri := range rules {
			rule := &rules[ri]
			if rule.layer == ignoreLayerOpenace {
				hasOpenace = true
				continue
			}
			if ignored == rule.negated && rule.matches(rel, isDir) {
				ignored = !rule.negated
			}
		}
	}
	if !hasOpenace {
		return ignored
	}
	for fi := range s {
		rules := s[fi].rules
		for ri := range rules {
			rule := &rules[ri]
			if rule.layer == ignoreLayerOpenace && ignored == rule.negated && rule.matches(rel, isDir) {
				ignored = !rule.negated
			}
		}
	}
	return ignored
}

func (s ruleStack) hasOpenaceDescendantInclude(rel string) bool {
	for _, frame := range s {
		if frame.rules.hasOpenaceDescendantInclude(rel) {
			return true
		}
	}
	return false
}

func (rules ignoreRules) Match(rel string, isDir bool) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" {
		return false
	}
	ignored := false
	hasOpenace := false
	for i := range rules {
		rule := &rules[i]
		if rule.layer == ignoreLayerOpenace {
			hasOpenace = true
			continue
		}
		if ignored == rule.negated && rule.matches(rel, isDir) {
			ignored = !rule.negated
		}
	}
	if !hasOpenace {
		return ignored
	}
	for i := range rules {
		rule := &rules[i]
		if rule.layer == ignoreLayerOpenace && ignored == rule.negated && rule.matches(rel, isDir) {
			ignored = !rule.negated
		}
	}
	return ignored
}

func (rules ignoreRules) hasOpenaceInclude() bool {
	for _, rule := range rules {
		if rule.layer == ignoreLayerOpenace && rule.negated {
			return true
		}
	}
	return false
}

func (rules ignoreRules) hasOpenaceDescendantInclude(rel string) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	if rel == "." || rel == "" {
		return false
	}
	for _, rule := range rules {
		if rule.layer == ignoreLayerOpenace && rule.negated && rule.canMatchInside(rel) {
			return true
		}
	}
	return false
}

// matches 判定单条规则是否命中 rel。dirOnly 语义(诊断 L3):尾随 /
// 的目录规则(如 build/)只匹配目录本身,同名普通文件不受影响——此前
// 该约束只在否定分支生效,非否定的目录规则会误伤同名文件。目录被
// 忽略后其内容仍按包含语义命中(路径模式经祖先命中/前缀包含,裸段
// 模式经非最终段命中),不受 dirOnly 约束影响。
func (rule *ignoreRule) matches(rel string, isDir bool) bool {
	rel, ok := rule.relForBase(rel)
	if !ok || rel == "" {
		return false
	}
	if rule.dirOnly && rule.negated && !isDir {
		return false
	}
	if rule.pathPattern {
		if rule.matchValue(rel) {
			if !rule.dirOnly || isDir {
				return true
			}
			// rel 是普通文件且规则只匹配目录:文件本身不命中;但其
			// 某个祖先目录命中该模式时(a/** 类通配才可能),按"目录
			// 被忽略则内容整体被忽略"的包含语义仍命中。此分支仅非
			// 否定规则可达(否定 + dirOnly + 文件已在上方提前返回)。
			for i := len(rel) - 1; i > 0; i-- {
				if rel[i] == '/' && rule.matchValue(rel[:i]) {
					return true
				}
			}
			return false
		}
		return !rule.negated && hasPathPrefix(rel, rule.pattern)
	}
	// 单段规则必要条件预筛（不替代 pathpkg.Match，仅在必不命中时提前返回）：
	// 单段模式仅在恰好为 "**" 时 doubleStar 为真（此时 requiredLiteral 为空不预筛）；
	// 其余命中路径（pathpkg.Match 在首个 '['/'\' 之前按原字节匹配字面字符，或 pattern == s）
	// 都要求命中段包含 requiredLiteral；非空 rel 的每一段与 pathpkg.Base(rel) 均为 rel 的子串，
	// 因此 rel 不含 requiredLiteral 时不可能命中。
	if rule.requiredLiteral != "" && !strings.Contains(rel, rule.requiredLiteral) {
		return false
	}
	if rule.negated {
		return rule.matchValue(pathpkg.Base(rel))
	}
	// 用 strings.IndexByte 逐段切出与 strings.Split(rel, "/") 完全相同的段序列
	// （含空段与末尾 / 后的余段），消除每条单段规则的切片分配。
	for rest := rel; ; {
		sep := strings.IndexByte(rest, '/')
		if sep < 0 {
			// dirOnly 规则命中最终段且该条目为普通文件时不命中，直接返回避免多余求值。
			if rule.dirOnly && !isDir {
				return false
			}
			return rule.matchValue(rest)
		}
		if rule.matchValue(rest[:sep]) {
			return true
		}
		rest = rest[sep+1:]
	}
}

// matchValue 与包级 matchPath(rule.pattern, value) 语义等价，复用解析期预计算结果：
//   - literal 为真时直接比较字符串（无通配元字符，pathpkg.Match 与 == 等价）；
//   - 否则交由 matchWildcardValue 按基线三步顺序求值。
//
// 将慢路径拆出以保证热路径上的 matchValue 可被编译器内联。
func (rule *ignoreRule) matchValue(value string) bool {
	if rule.literal {
		return rule.pattern == value
	}
	return rule.matchWildcardValue(value)
}

// matchWildcardValue 执行含通配元字符规则的三步回退求值，与基线 matchPath 顺序一致：
// 先对含 ** 段的模式用预切分 segments 按段匹配，再做整条 pathpkg.Match，最后回退字面相等，
// 以保留 **/[ 与 **/a[/]b 等边界行为。
func (rule *ignoreRule) matchWildcardValue(value string) bool {
	if rule.doubleStar && matchPathSegments(rule.segments, strings.Split(value, "/")) {
		return true
	}
	if ok, err := pathpkg.Match(rule.pattern, value); err == nil && ok {
		return true
	}
	return rule.pattern == value
}

func (rule ignoreRule) canMatchInside(dir string) bool {
	if rule.base != "" {
		if dir == rule.base {
			return true
		}
		if strings.HasPrefix(dir, rule.base+"/") {
			inside := strings.TrimPrefix(dir, rule.base+"/")
			return patternCanMatchInside(rule.pattern, inside)
		}
		return strings.HasPrefix(rule.base, dir+"/")
	}
	return patternCanMatchInside(rule.pattern, dir)
}

func patternCanMatchInside(pattern string, dir string) bool {
	if dir == "" {
		return true
	}
	if !strings.Contains(pattern, "/") {
		return false
	}
	if matchPath(pattern, dir) || strings.HasPrefix(pattern, dir+"/") {
		return true
	}
	if !hasDoubleStarSegment(pattern) {
		return false
	}
	prefix := prefixBeforeDoubleStar(pattern)
	return prefix == "" || dir == prefix || strings.HasPrefix(dir, prefix+"/") || strings.HasPrefix(prefix, dir+"/")
}

func prefixBeforeDoubleStar(pattern string) string {
	segments := strings.Split(pattern, "/")
	var prefix []string
	for _, segment := range segments {
		if segment == "**" {
			break
		}
		prefix = append(prefix, segment)
	}
	return strings.Join(prefix, "/")
}

func (rule *ignoreRule) relForBase(rel string) (string, bool) {
	if rule.base == "" {
		return rel, true
	}
	if rel == rule.base {
		return "", false
	}
	// basePrefix 在解析时预拼接为 base + "/"，避免每次判定重复拼接。
	if !strings.HasPrefix(rel, rule.basePrefix) {
		return "", false
	}
	return rel[len(rule.basePrefix):], true
}

func matchPath(pattern string, value string) bool {
	if hasDoubleStarSegment(pattern) && matchPathSegments(strings.Split(pattern, "/"), strings.Split(value, "/")) {
		return true
	}
	if ok, err := pathpkg.Match(pattern, value); err == nil && ok {
		return true
	}
	return pattern == value
}

func hasDoubleStarSegment(pattern string) bool {
	for _, segment := range strings.Split(pattern, "/") {
		if segment == "**" {
			return true
		}
	}
	return false
}

func matchPathSegments(patterns []string, values []string) bool {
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
		if matchPathSegments(patterns[1:], values) {
			return true
		}
		for i := range values {
			if matchPathSegments(patterns[1:], values[i+1:]) {
				return true
			}
		}
		return false
	}
	if len(values) == 0 {
		return false
	}
	if ok, err := pathpkg.Match(patterns[0], values[0]); (err == nil && ok) || patterns[0] == values[0] {
		return matchPathSegments(patterns[1:], values[1:])
	}
	return false
}

// hasPathPrefix 判定 rel 是否等于 prefix 或位于 prefix 目录之下。
// 与基线 strings.HasPrefix(rel, prefix+"/") 逐字节等价，避免 prefix 超过 32 字节时拼接分配。
func hasPathPrefix(rel string, prefix string) bool {
	return rel == prefix || (len(rel) > len(prefix) && rel[len(prefix)] == '/' && rel[:len(prefix)] == prefix)
}

// looksBinary 全量探测 NUL(诊断 L4):内容此刻已整读入内存(上限
// maxFileBytes),全量扫描无额外 IO 成本;NUL 是合法 UTF-8(U+0000),
// 只查前 8000 字节会让 NUL 靠后的伪文本绕过 utf8.Valid 进入索引。
func looksBinary(data []byte) bool {
	return bytes.IndexByte(data, 0) >= 0
}

// blobName 是文件身份哈希。摘要输入采用显式无歧义编码(诊断 L1):
//
//	sha256( decimal(len(rel)) "\x00" rel "\x00" content )
//
// 十进制长度前缀 + NUL 分隔使 (rel, content) → 输入字节串为单射:
// 长度段只含数字、以首个 NUL 终止,rel 按长度精确取回,余下为
// content——裸拼接 sha256(rel+content) 下 ("a","bc") 与 ("ab","c")
// 的歧义碰撞不再可构造。
//
// 本编码变更使全部 blobName 变化,属破坏性变更,随 chunk profile v4 /
// A2' 模板升级的同一未发布 BREAKING 窗口落地:全部消费方(statcache、
// legacy state.BlobNames、manifest FileEntry.ContentHash、ACE 上传)
// 均把 blobName 当不透明等值比较,无格式假设;升级后首次 sync 表现为
// 一次性全量变更(重上传/重建),chunk 级向量按 embedKey 复用不受影响。
func blobName(rel string, content []byte) string {
	h := sha256.New()
	io.WriteString(h, strconv.Itoa(len(rel)))
	h.Write([]byte{0})
	io.WriteString(h, rel)
	h.Write([]byte{0})
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

func cacheNamespace() string {
	namespace := strings.TrimSpace(os.Getenv("OPENACE_CACHE_NAMESPACE"))
	if namespace == "" {
		return "default"
	}
	namespace = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, namespace)
	namespace = strings.Trim(namespace, ".-")
	if namespace == "" {
		return "default"
	}
	return namespace
}

func cacheRoot() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("OPENACE_CACHE_DIR")); dir != "" {
		expanded, err := pathutil.ExpandUser(dir)
		if err != nil {
			return "", err
		}
		return filepath.Abs(expanded)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "openace-mcp"), nil
}

type CacheSnapshot struct {
	Dir       string `json:"cache_dir"`
	Namespace string `json:"cache_namespace"`
}

func CurrentCacheSnapshot() (CacheSnapshot, error) {
	dir, err := cacheRoot()
	if err != nil {
		return CacheSnapshot{}, err
	}
	return CacheSnapshot{
		Dir:       dir,
		Namespace: cacheNamespace(),
	}, nil
}
