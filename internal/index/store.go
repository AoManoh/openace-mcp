package index

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	activeFileName = "active.json"
	manifestsDir   = "manifests"
	segmentsDir    = "segments"
	stagingDir     = "staging"
	dirPerm        = 0o700
	filePerm       = 0o600
)

// ChunksFileName 是 segment 内 chunk 数据文件名（JSONL，每行一个 chunk）。
const ChunksFileName = "chunks.jsonl"

// LexicalDirName 是 segment 内 Bleve 索引目录名。
const LexicalDirName = "lexical.bleve"

// Store 管理单个 <workspace, profile> 的索引持久化目录。
// daemon 内同一 Store 的 Publish 由上层 singleflight 串行化。
type Store struct {
	root string
	// verifiedMu 保护 verified。verified 记录本进程内已通过校验的分段：键为
	// 分段 ID，值为当时的期望校验和与 chunks.jsonl 的文件身份，见
	// verifySegmentChunks。零值可用；引擎按工作区缓存 Store，记录随之保留。
	verifiedMu sync.Mutex
	verified   map[string]verifiedSegment
	// manifests 是本 Store 使用的 manifest 解码记录表；为 nil 时共用全进程表
	// processManifests，测试可替换为独立的小预算表。其锁与 verifiedMu 不嵌套持有。
	manifests *manifestCache
}

// manifestCacheBudget 是本进程保留的 manifest 文件内容的合计字节上限（各记录原始字节之和）。
// 预算只对原始字节记账，解码结果不计入；按一份约 2 万个文件、5.65 MB 的样本（解码结果约为
// 原始字节的 0.8 倍）估算，总占用约 115 MiB，该估算不是硬上限。单份 manifest 超过预算时不保留，
// 行为与无记录表时相同。
const manifestCacheBudget = 64 << 20

// manifestRawSlack 是 remember 允许原始字节切片保留的额外容量上限。
// os.ReadFile 对小文件至少分配 512 字节、对其余文件多分配 1 字节，正常读取的切片
// 额外容量都在此范围内，不会触发多余复制。
const manifestRawSlack = 512

// manifestCache 记录已解码的 manifest，键是 manifest 文件的路径。
// 全进程共用一张表而非每个 Store 独立持有：Store 的数量与单份 manifest 的大小都没有上限，
// 且 OpenExistingStore 创建的临时 Store 用完即弃、没有释放点把额度减回去，单表按合计原始字节数
// 记账才能对本进程保留的记录规模设定上限。
type manifestCache struct {
	mu      sync.Mutex
	entries map[string]*cachedManifest
	bytes   int64  // 各记录 len(raw) 之和，持锁观察始终不超过 budget
	clock   uint64 // 每次写入或命中加一
	budget  int64
}

// cachedManifest 是一份 manifest 文件的内容与它的解码结果。写入表之后 raw 与 manifest 不再修改，
// lastUsed 仅在持锁时更新。
type cachedManifest struct {
	raw      []byte
	manifest *Manifest
	lastUsed uint64
}

// processManifests 是本进程所有 Store 共用的记录表。
var processManifests = &manifestCache{budget: manifestCacheBudget}

// manifestTable 返回本 Store 使用的 manifest 记录表。
func (s *Store) manifestTable() *manifestCache {
	if s.manifests != nil {
		return s.manifests
	}
	return processManifests
}

// lookup 比较当前读到的文件内容与记录中的原始字节；字节完全一致时返回对应的解码结果，
// 否则返回 nil。bytes.Equal 在锁外执行，避免大文件比对阻塞其他路径的读写；仅在字节相同
// 且表项未被替换时更新 lastUsed。调用方负责复制返回值，不得直接暴露表内指针。
func (c *manifestCache) lookup(path string, data []byte) *Manifest {
	c.mu.Lock()
	entry := c.entries[path]
	c.mu.Unlock()
	if entry == nil || !bytes.Equal(entry.raw, data) {
		return nil
	}
	c.mu.Lock()
	if c.entries[path] == entry {
		c.clock++
		entry.lastUsed = c.clock
	}
	c.mu.Unlock()
	return entry.manifest
}

// remember 将一份解码结果写入记录表并按总字节预算淘汰最久未使用的其他记录。
// 单份超过预算时不保留，同时移除同键旧记录，避免同路径保留陈旧条目。
func (c *manifestCache) remember(path string, raw []byte, manifest *Manifest) {
	if int64(len(raw)) > c.budget {
		c.forget(path)
		return
	}
	// os.ReadFile 按读取前的文件大小分配缓冲区；文件随后被截短时容量会大于内容长度。
	// 保留前复制成贴合长度的切片，记账的字节数才与实际保留的内存相符。
	if cap(raw)-len(raw) > manifestRawSlack {
		raw = bytes.Clone(raw)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*cachedManifest)
	}
	if old, ok := c.entries[path]; ok {
		c.bytes -= int64(len(old.raw))
	}
	c.clock++
	c.entries[path] = &cachedManifest{
		raw:      raw,
		manifest: manifest,
		lastUsed: c.clock,
	}
	c.bytes += int64(len(raw))
	for c.bytes > c.budget {
		var victimKey string
		var victim *cachedManifest
		for k, entry := range c.entries {
			if k == path {
				continue
			}
			if victim == nil || entry.lastUsed < victim.lastUsed {
				victimKey = k
				victim = entry
			}
		}
		if victim == nil {
			break
		}
		c.bytes -= int64(len(victim.raw))
		delete(c.entries, victimKey)
	}
}

// forget 删除指定路径的记录并扣减合计字节数；读文件失败、解码或校验失败、
// 时间字段非 UTC、单份超预算或删除 revision 时调用。
func (c *manifestCache) forget(path string) {
	c.mu.Lock()
	if old, ok := c.entries[path]; ok {
		c.bytes -= int64(len(old.raw))
		delete(c.entries, path)
	}
	c.mu.Unlock()
}

// manifestCacheable 报告 m 是否可写入记录表。
// time.Local 不是 time.UTC 且不为 nil 时，解码出内部 Location 指针为空的只可能是以 Z 结尾或
// 缺省的时间，结果与进程状态无关。time.Local 是 time.UTC 或 nil 时分不出 Z 与 +00:00（后者也
// 解码出空指针），若之后 time.Local 改为其他零偏移时区会导致重新解码结果与记录不同，因此这一次
// 解码的结果不写入记录表；此前在 time.Local 非这两个值时写入的记录来自以 Z 结尾或缺省的时间，
// 与 time.Local 无关，之后仍然可以命中。带偏移的时间解码时，偏移与本地时区相同会指向 time.Local，
// 偏移与本地时区不同时使用固定偏移的时区对象（整点偏移的对象由标准库共用），这类 manifest 也不进入
// 记录表。构建写入的 manifest 两个时间均为 time.Now().UTC()。
func manifestCacheable(m *Manifest) bool {
	return time.Local != nil && time.Local != time.UTC && m.CreatedAt.Location() == time.UTC && m.ActivatedAt.Location() == time.UTC
}

// verifiedSegment 是一个分段的 chunks.jsonl 通过校验时的期望校验和与文件身份。
type verifiedSegment struct {
	checksum string
	identity fileIdentity
}

// checksumFileForVerify 是 VerifyManifest 计算分段校验和所用的函数。包级变量
// 只供测试统计计算次数，生产路径始终是 ChecksumFile。
var checksumFileForVerify = ChecksumFile

// NewStore 定位（必要时创建）索引根目录：
// <cacheDir>/<namespace>/engines/local-hybrid/<workspaceKey>/<profileKey>/
func NewStore(cacheDir string, namespace string, workspaceKey string, profileKey string) (*Store, error) {
	if cacheDir == "" || namespace == "" || workspaceKey == "" || profileKey == "" {
		return nil, errors.New("index store 需要非空的 cache/namespace/workspace/profile 标识")
	}
	root := StoreRoot(cacheDir, namespace, workspaceKey, profileKey)
	for _, sub := range []string{manifestsDir, segmentsDir, stagingDir} {
		if err := os.MkdirAll(filepath.Join(root, sub), dirPerm); err != nil {
			return nil, err
		}
	}
	return &Store{root: root}, nil
}

// StoreRoot 返回 NewStore 为该工作区与配置建立的子树根目录，不创建任何目录。
// 只读入口据此判断子树是否已经存在，避免为没有索引的工作区建出空子树。
func StoreRoot(cacheDir string, namespace string, workspaceKey string, profileKey string) string {
	return filepath.Join(cacheDir, namespace, "engines", "local-hybrid", workspaceKey, profileKey)
}

// Root 返回该 Store 的根目录（供状态上报）。
func (s *Store) Root() string { return s.root }

// OpenExistingStore 以既有子树根目录打开 Store(bench 跨子树向量复用工具
// 面;不创建目录,根不存在或缺 manifests 结构即报错——防误指新建空树)。
func OpenExistingStore(root string) (*Store, error) {
	info, err := os.Stat(filepath.Join(root, manifestsDir))
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("目录 %s 不是 index 子树根(缺 %s/)", root, manifestsDir)
	}
	return &Store{root: root}, nil
}

// NewBuildID 生成一次构建的随机标识（同时用作 segment ID 与 revision 后缀）。
func NewBuildID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

// BeginStaging 创建并返回一次构建的 staging 目录。
func (s *Store) BeginStaging(buildID string) (string, error) {
	path := filepath.Join(s.root, stagingDir, buildID)
	if err := os.MkdirAll(path, dirPerm); err != nil {
		return "", err
	}
	return path, nil
}

// DiscardStaging 删除一次构建的 staging 目录（取消/失败路径）。
func (s *Store) DiscardStaging(buildID string) error {
	return os.RemoveAll(filepath.Join(s.root, stagingDir, buildID))
}

// CleanupStaging 清空全部残留 staging（启动时调用；暗坑 K16）。
// active/previous revision 不受影响。
func (s *Store) CleanupStaging() error {
	entries, err := os.ReadDir(filepath.Join(s.root, stagingDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(s.root, stagingDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Publish 原子发布一次构建：
//  1. staging 目录整体改名为 segments/<最新 segment>（同卷 rename）；
//     stagingPath 为空表示 manifest-only 发布（如仅删除的 delta，D1），
//     跳过本步；
//  2. 写入 manifests/<revision>.json（temp+rename）；
//  3. 更新 active.json 指针（temp+Sync+rename+父目录 fsync）。
//
// 任一步骤中断都不影响当前 active revision 的可用性。
func (s *Store) Publish(manifest *Manifest, stagingPath string) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	if stagingPath != "" {
		segmentPath := filepath.Join(s.root, segmentsDir, manifest.NewestSegment().ID)
		if _, err := os.Stat(segmentPath); err == nil {
			return fmt.Errorf("segment %s 已存在，segment 不可覆盖", manifest.NewestSegment().ID)
		}
		if err := renameWithRetry(stagingPath, segmentPath); err != nil {
			return fmt.Errorf("发布 segment: %w", err)
		}
		// 目录项持久化与 active.json 的强度对齐（review S4，K1 原文落实）。
		syncDirBestEffort(filepath.Join(s.root, segmentsDir))
	}
	manifestPath := filepath.Join(s.root, manifestsDir, manifest.Revision+".json")
	if err := writeFileAtomic(manifestPath, mustJSON(manifest)); err != nil {
		return fmt.Errorf("写入 manifest: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(s.root, activeFileName), mustJSON(activePointer{Revision: manifest.Revision})); err != nil {
		return fmt.Errorf("更新 active 指针: %w", err)
	}
	return nil
}

// ActiveRevision 读取 active 指针；不存在时返回 ok=false。
func (s *Store) ActiveRevision() (string, bool, error) {
	var pointer activePointer
	err := decodeJSONFile(filepath.Join(s.root, activeFileName), &pointer)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if pointer.Revision == "" {
		return "", false, errors.New("active.json 缺少 revision")
	}
	return pointer.Revision, true, nil
}

// LoadManifest 读取、校验并归一化指定 revision 的 manifest
// （v1 归一为单段 v2 视图，D1）。
// 每次调用仍完整读出文件并与记录中的原始字节逐字节比对：原地等长改写可以保留文件大小、
// 修改时间与 inode，仅靠元数据无法发现内容变化。命中时返回记录的深拷贝，防止调用方修改
// 容器影响后续调用；写入记录表时同样存入独立副本，保证表内数据不可变。
// 并发读同一未命中 revision 时各 goroutine 独立解码，后写入覆盖先写入，晚到的失败会
// 删除同键记录，仅影响后续命中率、不影响各次调用的返回值。
func (s *Store) LoadManifest(revision string) (*Manifest, error) {
	return s.loadManifest(revision, json.Unmarshal)
}

func (s *Store) loadManifest(revision string, unmarshal func([]byte, any) error) (*Manifest, error) {
	path := filepath.Join(s.root, manifestsDir, revision+".json")
	cache := s.manifestTable()
	data, err := os.ReadFile(path)
	if err != nil {
		cache.forget(path)
		return nil, err
	}
	if cached := cache.lookup(path, data); cached != nil {
		return cached.Clone(), nil
	}
	var manifest Manifest
	if err := unmarshal(data, &manifest); err != nil {
		cache.forget(path)
		return nil, err
	}
	if err := manifest.Validate(); err != nil {
		cache.forget(path)
		return nil, err
	}
	manifest.Normalize()
	if int64(len(data)) <= cache.budget && manifestCacheable(&manifest) {
		cache.remember(path, data, manifest.Clone())
	} else {
		cache.forget(path)
	}
	return &manifest, nil
}

// SegmentPathFor 返回指定 segment 的目录。
func (s *Store) SegmentPathFor(segmentID string) string {
	return filepath.Join(s.root, segmentsDir, segmentID)
}

// SegmentPath 返回 manifest 最新 segment 的目录（v1 语义下即唯一 segment）。
func (s *Store) SegmentPath(manifest *Manifest) string {
	return s.SegmentPathFor(manifest.NewestSegment().ID)
}

// VerifyManifest 校验 revision 数据完整性：逐 segment 的 chunks checksum
// 与 lexical 目录存在性。Bleve 索引自身的深度校验由打开动作完成
// （打开失败视为损坏）。
func (s *Store) VerifyManifest(manifest *Manifest) error {
	segments := manifest.Segments
	if len(segments) == 0 {
		segments = []SegmentRef{manifest.NewestSegment()}
	}
	for _, segment := range segments {
		dir := s.SegmentPathFor(segment.ID)
		if err := s.verifySegmentChunks(segment, filepath.Join(dir, ChunksFileName)); err != nil {
			return err
		}
		if info, err := os.Stat(filepath.Join(dir, LexicalDirName)); err != nil || !info.IsDir() {
			return fmt.Errorf("segment %s lexical 索引目录缺失: %v", segment.ID, err)
		}
	}
	return nil
}

// verifySegmentChunks 校验一个分段的 chunks.jsonl。分段发布后不再改写，本进程
// 内该文件的大小、修改时间与 inode（取不到 inode 的平台只比前两项）都没变、
// 期望校验和也相同时，沿用上次的结果，不再重读整个文件：一个 6 段、共 390 MB
// 的工作区，改动前每次检索要完整重算三次（约 1 秒）。文件被改写时
// 身份随之改变，照常重算并报出损坏；校验失败时删除记录，下一次重新计算。
// 先取身份再算校验和：两步之间文件若被改写，记下的是改写前的身份，下一次
// 比对必然不一致而重算，不会把新内容当成已校验。
func (s *Store) verifySegmentChunks(segment SegmentRef, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		s.forgetVerified(segment.ID)
		return fmt.Errorf("读取 segment %s chunks 数据: %w", segment.ID, err)
	}
	identity := identityOf(info)
	s.verifiedMu.Lock()
	cached, ok := s.verified[segment.ID]
	s.verifiedMu.Unlock()
	if ok && cached.checksum == segment.ChunksChecksum && cached.identity == identity {
		return nil
	}
	sum, err := checksumFileForVerify(path)
	if err != nil {
		s.forgetVerified(segment.ID)
		return fmt.Errorf("读取 segment %s chunks 数据: %w", segment.ID, err)
	}
	if sum != segment.ChunksChecksum {
		s.forgetVerified(segment.ID)
		return fmt.Errorf("segment %s chunks checksum 不匹配: manifest=%s 实际=%s", segment.ID, segment.ChunksChecksum, sum)
	}
	s.verifiedMu.Lock()
	if s.verified == nil {
		s.verified = make(map[string]verifiedSegment)
	}
	s.verified[segment.ID] = verifiedSegment{checksum: sum, identity: identity}
	s.verifiedMu.Unlock()
	return nil
}

// forgetVerified 删除一个分段的校验记录：校验失败或分段目录被删除时调用。
func (s *Store) forgetVerified(segmentID string) {
	s.verifiedMu.Lock()
	delete(s.verified, segmentID)
	s.verifiedMu.Unlock()
}

// ListRevisions 返回全部持久化 manifest 的 revision 标识（无序）。
func (s *Store) ListRevisions() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, manifestsDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	revisions := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		revisions = append(revisions, name[:len(name)-len(".json")])
	}
	return revisions, nil
}

// RemoveRevision 删除一个 revision 的 manifest，并回收仅被其引用的
// segment。调用方必须保证该 revision 不是 active/previous 且无打开句柄。
// v2 起 segment 可被多个 revision 共享（delta 链，D1），删除顺序为
// manifest 先（消除引用）、无引用 segment 后：中断残留的孤儿 segment
// 由启动清理回收（暗坑 K42）。
func (s *Store) RemoveRevision(revision string) error {
	manifest, err := s.LoadManifest(revision)
	manifestPath := filepath.Join(s.root, manifestsDir, revision+".json")
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		// manifest 已不可读：仍尝试移除残留文件。
		return os.Remove(manifestPath)
	}
	if err := os.Remove(manifestPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	// 正在进行的一次读取若在删除前已读到文件内容，可能在此之后把记录写回表里；
	// 只要这个文件仍然不存在，这条记录就不会被返回（之后读取此 revision 因文件不存在
	// 而失败并再次删除）；若以后同名文件以完全相同的字节重新出现则会命中，返回的内容与
	// 重新解码相同。该记录占用的内存受记录表合计字节预算限制。
	s.manifestTable().forget(manifestPath)
	referenced, err := s.referencedSegments()
	if err != nil {
		return err
	}
	for _, segment := range manifest.Segments {
		if referenced[segment.ID] {
			continue
		}
		if err := removeAllWithRetry(s.SegmentPathFor(segment.ID)); err != nil {
			return err
		}
		s.forgetVerified(segment.ID)
	}
	return nil
}

// referencedSegments 扫描全部剩余 manifest，返回被引用的 segment 集。
func (s *Store) referencedSegments() (map[string]bool, error) {
	revisions, err := s.ListRevisions()
	if err != nil {
		return nil, err
	}
	referenced := make(map[string]bool, len(revisions))
	for _, revision := range revisions {
		manifest, err := s.LoadManifest(revision)
		if err != nil {
			continue
		}
		for _, segment := range manifest.Segments {
			referenced[segment.ID] = true
		}
	}
	return referenced, nil
}

// ErrNoUsableRevision 表示 active 与 previous 均不可用。
var ErrNoUsableRevision = errors.New("没有可用的索引 revision")

// MaxRevisionChain 是 previous 链遍历的深度上限（review S3）：正常保留
// 链长 ≤2（active+previous），上限只在链被外部损坏/成环时兜底。
const MaxRevisionChain = 16

// ResolveUsable 返回首个通过校验的 revision：active 优先，损坏时沿
// previous 链回退（暗坑 K1/K2 的恢复路径）。回退发生时返回的 degradedFrom
// 记录被跳过的损坏 revision，供状态上报。链遍历带环检测与深度上限
// （review S3：被外部编辑成环的 manifest 不得挂起 daemon）。
func (s *Store) ResolveUsable() (*Manifest, []string, error) {
	revision, ok, err := s.ActiveRevision()
	if err != nil || !ok {
		return nil, nil, errOrNoRevision(err)
	}
	var skipped []string
	visited := make(map[string]bool)
	for revision != "" && !visited[revision] && len(visited) < MaxRevisionChain {
		visited[revision] = true
		manifest, err := s.LoadManifest(revision)
		if err != nil {
			skipped = append(skipped, revision)
			break
		}
		if verifyErr := s.VerifyManifest(manifest); verifyErr == nil {
			return manifest, skipped, nil
		}
		skipped = append(skipped, revision)
		revision = manifest.PreviousRevision
	}
	return nil, skipped, ErrNoUsableRevision
}

// CleanupOrphanSegments 删除不被任何 manifest 引用的 segment 目录
// （review S5：Publish 在 rename 之后中断会留下孤儿 segment；
// v2 起同时兜底 RemoveRevision 中断残留，暗坑 K42）。
// 与 CleanupStaging 同时机（store 创建时）调用。
func (s *Store) CleanupOrphanSegments() error {
	referenced, err := s.referencedSegments()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(s.root, segmentsDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || referenced[entry.Name()] {
			continue
		}
		if err := removeAllWithRetry(filepath.Join(s.root, segmentsDir, entry.Name())); err != nil {
			return err
		}
		s.forgetVerified(entry.Name())
	}
	return nil
}

func errOrNoRevision(err error) error {
	if err != nil {
		return err
	}
	return ErrNoUsableRevision
}

// WriteFileAtomic 把 writeFileAtomic 提供给 index 包之外同样需要持久性的
// 状态文件，例如 localengine 的 Batch 作业状态 bulk-jobs.json。
func WriteFileAtomic(path string, data []byte) error {
	return writeFileAtomic(path, data)
}

// writeFileAtomic 以"同目录 temp + Sync + rename + 父目录 fsync"写文件，
// 保证读者要么看到旧内容要么看到完整新内容（暗坑 K1）。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, filePerm); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := renameWithRetry(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	syncDirBestEffort(dir)
	return nil
}

// renameWithRetry 对访问拒绝类瞬时失败做有界重试（Stage 4 D9/S14：
// Windows/WSL 上 AV、索引器的瞬时句柄可让 rename 短暂失败；其余错误
// 立即返回）。
func renameWithRetry(oldPath string, newPath string) error {
	var err error
	for attempt, delay := 0, 25*time.Millisecond; attempt < 3; attempt, delay = attempt+1, delay*2 {
		err = os.Rename(oldPath, newPath)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrPermission) && !isTransientRenameErr(err) {
			return err
		}
		time.Sleep(delay)
	}
	return err
}

// removeAllWithRetry 对占用类瞬时失败做与 renameWithRetry 同款有界重试:
// Windows 上已映射(mmap)或被 AV/索引器持有的文件删除报 access denied/
// being used,向量段映射在引用归零 Close 后仍可能有毫秒级句柄尾巴。
// 重试耗尽的失败由调用方决定呈现;孤儿目录由下次启动 CleanupOrphanSegments
// 兜底回收。
func removeAllWithRetry(path string) error {
	var err error
	for attempt, delay := 0, 25*time.Millisecond; attempt < 3; attempt, delay = attempt+1, delay*2 {
		err = os.RemoveAll(path)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrPermission) && !isTransientRenameErr(err) {
			return err
		}
		time.Sleep(delay)
	}
	return err
}

// isTransientRenameErr 识别"文件被占用"类瞬时错误文本（跨平台错误码
// 不统一，按保守子串匹配）。
func isTransientRenameErr(err error) bool {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"access is denied", "being used by another process", "resource busy", "device or resource busy"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// syncDirBestEffort 对目录执行 fsync；Windows 与部分挂载文件系统
// 不支持目录 fsync，失败时忽略（文件本身已 Sync，rename 原子性由
// 文件系统保证）。
func syncDirBestEffort(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

func mustJSON(value any) []byte {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		panic(err)
	}
	return data
}
