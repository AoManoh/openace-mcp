// Package localengine 实现 local-hybrid 检索引擎：扫描工作区（复用
// workspace 包的 AssetPolicy 文件选择与忽略规则）、按 chunk profile 切分、
// 建 Bleve BM25 词法索引，配置了 embedding provider 时再为 chunk 生成向量，
// 然后发布为不可变的 revision（一次发布的索引版本，由若干只读 segment
// 目录与一份 manifest 组成）供检索。词法路径不依赖任何凭据与网络，是
// 完整能力而不是降级：未配置 provider 时结果不带 [DEGRADED] 标记，状态
// 里也没有 semantic 字段。
package localengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AoManoh/openace-mcp/internal/chunk"
	"github.com/AoManoh/openace-mcp/internal/embedding"
	"github.com/AoManoh/openace-mcp/internal/engine"
	"github.com/AoManoh/openace-mcp/internal/fusion"
	"github.com/AoManoh/openace-mcp/internal/index"
	"github.com/AoManoh/openace-mcp/internal/lexical"
	"github.com/AoManoh/openace-mcp/internal/pathutil"
	"github.com/AoManoh/openace-mcp/internal/rerank"
	"github.com/AoManoh/openace-mcp/internal/workspace"
)

const (
	// EngineID 是引擎标识，写入 manifest、状态与检索结果。
	EngineID = "local-hybrid"
	// EngineVersion 写入 manifest 的 engine_version 字段，标记索引由哪一代
	// 引擎产出：当前这一代引入了多 segment 的 manifest v2、embedding journal
	// （已付费但尚未进入 revision 的向量暂存文件）与跨进程写锁。v1 manifest
	// 读取时归一为单段的 v2 视图，升级不重建索引。目前没有代码路径按该值
	// 做判断，只供人核对。
	EngineVersion = "stage4"
	// policyHash 写入 manifest 的 policy_hash 字段，标记扫描复用的 workspace
	// AssetPolicy（文件选择与忽略规则）版本。
	policyHash = "workspace-assetpolicy-v1"
	// defaultTopK 是纯词法配置下的词法召回深度。
	defaultTopK = 20
	// hybridRouteTopK 是配置了语义路（向量检索）时词法与向量两路各自的
	// 召回深度，融合前每路最多取这么多候选。深度是评测中固定的常数，
	// 不提供环境变量。
	hybridRouteTopK = 60
	// rerankHeadLimit 是送去精排（rerank：让 provider 对头部候选重新排序）
	// 的候选数上限；实际送审数还受 rerank token 预算截断，窗口外的候选按
	// 融合序跟在后面。
	rerankHeadLimit = 50
)

// Engine 是 local-hybrid 引擎，daemon 进程内只有一个实例：全部索引句柄、
// 构建去重表与 provider 客户端都挂在它上面。客户端若按任务实例化，并发
// 构建会独立计数和限速，收到 429 后各自退避。单例使构建共用索引治理状态，
// 查询与索引共用显式请求预算。启用治理器时两者的熔断器独立；关闭时共用。
type Engine struct {
	profile chunk.Profile
	// storeProfile 是索引子树目录名的 profile 段：chunk profile 加词法评分
	// 标记（如 default-v8+lex-bm25），配置了 embedding 再追加
	// "+emb-<ProfileHash>-<模板版本>"。词法评分模型、embedding 身份或模板
	// 一变就换子树全量重建，旧子树保留，不同评分模型的词法段与不同身份的
	// 向量都不会混进同一索引。
	storeProfile string
	// fingerprint 是引擎配置指纹（见 Options.Fingerprint），随 ServedBy 广播
	// 给 wrapper：wrapper 只复用指纹一致的 daemon，用户改了 provider 或降级
	// 配置后不会静默连上仍按旧配置运行的 daemon。
	fingerprint string
	// fingerprintComponents 是指纹各组成项的说明（见
	// Options.FingerprintComponents），只读，由 EngineProfileComponents 复制返回。
	fingerprintComponents map[string]string

	embedCfg      embedding.Config
	embedClient   *embedding.Client
	rerankCfg     rerank.Config
	rerankClient  *rerank.Client
	rerankDegrade DegradeMode
	// lexWeights 是词法各子句（内容、路径、符号等）的权重，默认
	// lexical.DefaultWeights()；评测程序 openace-bench 经 Options 覆盖做
	// 权重扫描，定值后冻结进 DefaultWeights。
	lexWeights lexical.Weights
	// fusion 是 RRF 融合参数，默认 fusion.DefaultParams()（K=20，词法权重
	// 0.15，向量权重 0.85，四语料评测后冻结）；同样只由评测程序经 Options
	// 覆盖。
	fusion fusion.Params
	// qualityStrict 为 true（OPENACE_QUALITY_STRICT=on）时，语义链路出现
	// 任一缺口都报错而不降级放行。缺口包括覆盖率不足、查询嵌入失败、
	// 配置了 rerank 但未生效、任何降级原因。
	qualityStrict bool
	// queryBuildWait 大于 0 时，查询等待在建索引最多等这么久；0 表示一直
	// 等到构建完成。
	queryBuildWait time.Duration
	// buildWaitSlice 是有界等待的分片长度：每片结束核对一次构建的嵌入 ETA，
	// ETA 超出剩余预算且已有旧 revision 可以应答时提前放弃等待，让查询
	// 用旧索引降级应答。大仓重建的 ETA 是分钟级，等满整个预算再降级只是
	// 增加延迟。测试可以调小。
	buildWaitSlice time.Duration
	// heavySlots 是同一用户跨进程共享的重型构建名额（OPENACE_HEAVY_BUILD_SLOTS，
	// 见 heavy_build.go）；目录在 New 时按当时的系统临时目录定下。
	heavySlots *index.HeavyBuildSlots
	// freshnessWindow 大于 0 时，最近一次成功构建的开始时刻（lastSyncOK）
	// 距今不足该时长的查询跳过内联扫描，直接用现有 revision；该时长只限定
	// 跳过扫描的时间，构建失败或尚未完成时返回的旧索引仍可能更早。
	freshnessWindow time.Duration
	// lexicalFirst 控制首次构建时是否先发布只有词法索引的中间 revision，
	// 生产默认 true；只能经 Options.DisableLexicalFirst 在程序内关闭，不
	// 提供环境变量，避免再多一个需要纳入配置指纹判定的开关。
	lexicalFirst bool
	// fragmentGate 开启实验性的碎片过滤（见 fragment_gate.go）：在精排之后
	// 从结果里去掉行窗口切分产生的纯日期、纯符号碎片块。只能经 Options
	// 在程序内开启，生产没有对应环境变量，默认 false。
	fragmentGate bool

	// createdAt 是引擎创建时刻，ProviderUsage 的累计从这里开始。
	createdAt time.Time

	mu       sync.Mutex
	inflight map[string]*buildCall
	statuses map[string]*wsStatus
	stores   map[string]*index.Store
	handles  map[string]*revisionHandle
	// vectorSegments 是引擎级的向量 segment 缓存，键含目录、维度与校验和。
	// active 与 previous revision 共享同一 segment 时内存里只有一份，按
	// 持有它的句柄数引用计数，归零即释放。
	vectorMu       sync.Mutex
	vectorSegments map[string]*sharedVectorIndex
	// vectorRetained 记录每个工作区（键为 workspaceKey）在最近一次发布时留下的向量段
	// 引用：新 active revision 仍引用、当时已加载的 mmap 分段的缓存键。下一次检索打开
	// 新 revision 的句柄时这些分段直接命中段缓存，不重新映射与校验；下一次发布按新
	// manifest 重新核对，引擎关闭时全部释放。见 retainActiveVectorSegments。
	vectorRetained map[string][]string
	// segmentMetaMu 保护 segmentMetaCache：各分段 chunks.jsonl 解码出的按文件
	// 分组的元数据，键为分段目录加 chunks 校验和，见 segment_meta_cache.go。
	segmentMetaMu    sync.Mutex
	segmentMetaCache map[string]*segmentMetaEntry
	// repair 记录查询期发现向量文件损坏或缺失的工作区（键为 workspaceKey），
	// 下次同步强制全量重建向量；构建开始时取走标记。
	repair map[string]bool
	// gapFillPause 记录处于“内容变化时暂停全量补缺”的工作区（键为
	// workspaceKey，值为写进 workspace_status 的说明），由 noteGapFillOutcome
	// 登记与清除，gapFillEligible 据此让内容变化的同步保持 delta。只存在
	// 内存里，daemon 重启后重新尝试补缺口。
	gapFillPause map[string]string
	// journals 是每个工作区的 embedding journal（已付费但尚未进入 revision
	// 的向量暂存文件）与持久化拒绝集：构建被取消或进程被杀时已付费批次
	// 不丢；provider 返回零向量或 NaN 的内容记入拒绝集，跨重启不再重复
	// 送审付费。只在配置了 embedding provider 时创建。
	journals map[string]*index.Journal
	// statCaches 是每个工作区一个的扫描 stat 缓存：大小与 mtime 都没变的
	// 文件跳过重新哈希。构建持写锁串行执行，缓存自身仍加锁。
	statCaches map[string]*workspace.StatCache
	// statSnapshots 记录每个工作区 stat 快照的加载与保存情况（stat_snapshot.go），
	// 与 statCaches 同时建立。
	statSnapshots map[string]*statSnapshotState
	// firstTouchKicks 记录正在后台做首触同步的工作区（首触：daemon 启动后
	// 某工作区的第一次查询），每个工作区最多一个后台同步 goroutine。
	firstTouchKicks sync.Map
	// lastSyncOK 是每个工作区最近一次成功构建的开始时刻（buildCall.startedAt），
	// 只在构建成功后写入，失败的构建不改动它，是新鲜度窗口与首触判定的依据。
	// 记开始时刻而不记完成时刻：扫描在构建开始之后进行，扫描结束到构建完成
	// 之间写入的文件不在这次发布的 revision 里；按完成时刻计算窗口，嵌入耗时
	// 超过窗口的构建结束后，查询还会再跳过一个完整窗口才扫描到这些文件。
	lastSyncOK      map[string]time.Time
	refreshFailures map[string]string
	// locks 是每个工作区的跨进程写锁，首次构建时获取、Close 时释放。有了
	// 锁，daemon 是唯一索引写入者就从假设变成机制：两个进程共享同一 cache
	// 子树时不会互相覆盖。
	locks  map[string]*index.ProcessLock
	closed bool
	// sharedMu 保护 shared：按 embedding 身份共享的向量库（见
	// shared_vectors.go），配置了 embedding 时第一次构建用到才打开，Close
	// 时关闭本进程的段文件。
	sharedMu sync.Mutex
	shared   *index.SharedVectors
	// logf 写进程日志，来自 Options.Logf，未设置时丢弃。
	logf func(format string, args ...any)
	// orphanTTL 是孤儿索引子树的宽限期（0 不自动删除）；gcStop 在 Close 时关闭，
	// 停止后台回收。
	orphanTTL time.Duration
	gcStop    chan struct{}
	// worktreeSeed 为真时 git worktree 首次构建从主仓库的索引起步。
	worktreeSeed bool
}

// 编译期断言：Engine 实现全部引擎契约接口。
var (
	_ engine.Service            = (*Engine)(nil)
	_ engine.WorkspaceInspector = (*Engine)(nil)
	_ engine.ChangeDetector     = (*Engine)(nil)
	_ engine.BackgroundSyncer   = (*Engine)(nil)
	_ engine.Lifecycle          = (*Engine)(nil)
)

// New 创建 local-hybrid 引擎。opts 为零值时是纯词法行为：不配置 embedding
// 与 rerank，精排降级模式为 allow。
//   - OPENACE_QUALITY_STRICT=on 但没有可用的 embedding provider：构造期报错。
//     严格档承诺完整的语义质量，没有 provider 时每次查询都会因缺口失败，
//     在启动时指出配置错误比查询期反复失败更早暴露问题。
//   - 索引子树名带词法评分标记（+lex-bm25），评分模型变化同样进入新子树
//     全量重建，旧子树保留。
//   - 配置了 embedding：创建客户端，索引子树名追加 embedding 身份与模板
//     版本，换模型、换维度或换模板都进入新子树全量重建，旧子树保留。
//   - 配置了 rerank：创建客户端。
func New(opts Options) (*Engine, error) {
	e := &Engine{
		createdAt:       time.Now().UTC(),
		profile:         chunk.DefaultProfile(),
		rerankDegrade:   normalizeDegrade(opts.RerankDegrade),
		lexWeights:      lexical.DefaultWeights(),
		inflight:        make(map[string]*buildCall),
		statuses:        make(map[string]*wsStatus),
		stores:          make(map[string]*index.Store),
		handles:         make(map[string]*revisionHandle),
		vectorSegments:  make(map[string]*sharedVectorIndex),
		vectorRetained:  make(map[string][]string),
		repair:          make(map[string]bool),
		gapFillPause:    make(map[string]string),
		journals:        make(map[string]*index.Journal),
		statCaches:      make(map[string]*workspace.StatCache),
		statSnapshots:   make(map[string]*statSnapshotState),
		lastSyncOK:      make(map[string]time.Time),
		refreshFailures: make(map[string]string),
		locks:           make(map[string]*index.ProcessLock),
		logf:            opts.Logf,
		orphanTTL:       opts.OrphanIndexTTL,
		worktreeSeed:    opts.WorktreeSeed,
		gcStop:          make(chan struct{}),
	}
	if e.logf == nil {
		e.logf = func(string, ...any) {}
	}
	if opts.LexicalWeights != nil {
		e.lexWeights = *opts.LexicalWeights
	}
	e.fusion = fusion.DefaultParams()
	if opts.FusionParams != nil {
		e.fusion = *opts.FusionParams
	}
	// 严格档没有 embedding provider 时每次查询都会失败，在构造期按配置
	// 错误拒绝，不等到查询期。
	if opts.QualityStrict && !opts.Embedding.Enabled {
		return nil, fmt.Errorf("%s=on 需要已配置的 embedding provider(语义质量契约无从谈起)", EnvQualityStrict)
	}
	e.qualityStrict = opts.QualityStrict
	e.queryBuildWait = opts.QueryBuildWait
	e.buildWaitSlice = 5 * time.Second
	e.heavySlots = index.NewHeavyBuildSlots(index.DefaultHeavyBuildDir(), opts.HeavyBuildSlots)
	e.freshnessWindow = opts.FreshnessWindow
	e.lexicalFirst = !opts.DisableLexicalFirst
	e.fragmentGate = opts.FragmentGate
	// 词法评分标记进子树名：未设置评分模型的旧二进制按 Bleve 默认 TF-IDF
	// 建出的子树（default-v8、default-v8+emb-…）不再被打开，旧段既不会与
	// BM25 段混排，也不会被当作 BM25 服务。首次同步在新子树全量重建词法
	// 索引；embedding 身份与模板未变时，旧子树 revision 的向量经
	// mergeSiblingProfileVectors 按 embedKey 复用，送审前再经
	// siblingPaidStateFor 只读检查旧子树 journal、拒绝集与 Batch 作业状态，
	// 已付费的向量直接复用，旧状态无法确认或尚未回收时暂停送审（见
	// profile_reuse.go）。旧子树原样保留，换回旧二进制时仍可使用。
	e.storeProfile = e.profile.ID + "-v" + e.profile.Version + "+lex-" + lexical.ScoringModel
	// TemplateVersion 的唯一来源是 embedTemplateVersion：它同时参与
	// ProfileHash 与索引子树后缀，两处必须取同一常量，否则 wrapper 与
	// daemon 算出的指纹会不一致。
	opts.Embedding.TemplateVersion = embedTemplateVersion
	// 维度未显式配置时在这里探测一次（先查 cache 根目录的缓存，命中则零调用）：
	// 索引子树名含维度，定不下维度就无从打开或建立索引。探测失败返回
	// *embedding.DimensionProbeError，错误文本提示可设 OPENACE_EMBEDDING_DIMENSION
	// 跳过探测；不会静默退到词法。daemon 与 MCP direct 模式经 NewService 构造，
	// 探测失败时服务照常启动并在后台重试（见 service.go）。
	if opts.Embedding.Enabled && opts.Embedding.DimensionAuto {
		resolved, err := embedding.ResolveDimension(context.Background(), opts.Embedding, dimensionCacheDir())
		var warn *embedding.CacheWriteWarning
		if err != nil && !errors.As(err, &warn) {
			return nil, err
		}
		opts.Embedding = resolved
	}
	e.embedCfg = opts.Embedding
	if opts.Embedding.Enabled {
		client, err := embedding.NewClient(opts.Embedding)
		if err != nil {
			return nil, err
		}
		// 单次尝试超时被放弃的请求可能仍被计费，每次写一行 daemon 日志。
		client.SetLogf(e.logf)
		e.embedClient = client
		// 索引子树按 embedding 身份隔离：ProfileHash 覆盖 provider、端点、
		// 模型、维度、dtype 与模板版本，模板版本另以明文缀在后面便于辨认。
		// 任一项变化即换子树全量重建，旧子树保留可回退，不同身份的向量
		// 不会混进同一索引；未配置 embedding 时子树名与纯词法配置完全一致。
		e.storeProfile += embeddingSubtreeSuffix(opts.Embedding)
	}
	e.rerankCfg = opts.Rerank
	if opts.Rerank.Enabled {
		client, err := rerank.NewClient(opts.Rerank)
		if err != nil {
			return nil, err
		}
		client.SetLogf(e.logf)
		e.rerankClient = client
	}
	e.fingerprint = engineFingerprint(opts)
	e.fingerprintComponents = engineFingerprintComponents(opts)
	e.startOrphanGC()
	return e, nil
}

// engineFingerprint 返回 New 构造出的引擎会报告的配置指纹：模板版本取
// embedTemplateVersion 后计算，与 OptionsFromEnv 的做法相同。维度未显式配置时
// 指纹只记 auto，不含探测结果，所以维度探测成功前后指纹不变。
func engineFingerprint(opts Options) string {
	opts.Embedding.TemplateVersion = embedTemplateVersion
	return opts.Fingerprint()
}

// engineFingerprintComponents 返回与 engineFingerprint 同一口径（模板版本取
// embedTemplateVersion）的指纹组成项说明。
func engineFingerprintComponents(opts Options) map[string]string {
	opts.Embedding.TemplateVersion = embedTemplateVersion
	return opts.FingerprintComponents()
}

// copyComponents 返回组成项说明的副本，调用方修改返回值不影响引擎内的记录。
func copyComponents(components map[string]string) map[string]string {
	out := make(map[string]string, len(components))
	for name, value := range components {
		out[name] = value
	}
	return out
}

// dimensionCacheDir 返回维度探测缓存所在的 cache 根目录；取不到时返回空，
// ResolveDimension 收到空目录时只探测、不读写缓存。
func dimensionCacheDir() string {
	if snap, err := workspace.CurrentCacheSnapshot(); err == nil {
		return snap.Dir
	}
	return ""
}

// embeddingSubtreeSuffix 是索引子树名里的 embedding 身份段
// "+emb-<ProfileHash>-<模板版本>"。子树名以同一段结尾的兄弟子树属于同一
// embedding 身份，profile_reuse.go 据此找出送审前要只读检查的旧子树。
func embeddingSubtreeSuffix(cfg embedding.Config) string {
	return "+emb-" + cfg.ProfileHash() + "-" + embedTemplateVersion
}

// EngineProfileFingerprint 实现 engine.ProfileIdentifier，返回配置指纹供
// daemon 复用判定。
func (e *Engine) EngineProfileFingerprint() string {
	return e.fingerprint
}

// EngineProfileComponents 实现 engine.ProfileComponentReporter，返回指纹各组成
// 项说明的副本。
func (e *Engine) EngineProfileComponents() map[string]string {
	return copyComponents(e.fingerprintComponents)
}

// semanticEnabled 报告是否配置了 embedding provider，即语义路是否可用。
func (e *Engine) semanticEnabled() bool {
	return e.embedClient != nil
}

// statCacheFor 返回该工作区的扫描 stat 缓存，没有则创建：有可用的 stat 快照时装入
// 其中的条目（loadStatCache）。加载要读 manifest 与快照文件，不在 e.mu 下进行；并发
// 创建时以先登记的为准。
func (e *Engine) statCacheFor(workspaceKey string, root pathutil.WorkspaceRoot) *workspace.StatCache {
	e.mu.Lock()
	cache, ok := e.statCaches[workspaceKey]
	e.mu.Unlock()
	if ok {
		return cache
	}
	loaded, state := e.loadStatCache(workspaceKey, root)
	e.mu.Lock()
	defer e.mu.Unlock()
	if existing, ok := e.statCaches[workspaceKey]; ok {
		return existing
	}
	e.statCaches[workspaceKey] = loaded
	e.statSnapshots[workspaceKey] = state
	return loaded
}

// fusionParams 返回本实例的 RRF 融合参数。
func (e *Engine) fusionParams() fusion.Params {
	return e.fusion
}

// markVectorRepair 登记查询期发现的向量文件损坏或缺失，下次同步对该工作区
// 强制全量重建向量。
func (e *Engine) markVectorRepair(workspaceKey string) {
	e.mu.Lock()
	e.repair[workspaceKey] = true
	e.mu.Unlock()
}

// consumeVectorRepair 取出并清除修复标记，构建开始时调用。
func (e *Engine) consumeVectorRepair(workspaceKey string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.repair[workspaceKey] {
		delete(e.repair, workspaceKey)
		return true
	}
	return false
}

// vectorRepairPending 只读查询修复标记，WorkspaceChanged 用它判断是否需要
// 同步。
func (e *Engine) vectorRepairPending(workspaceKey string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.repair[workspaceKey]
}

// journalFor 返回该工作区的 embedding journal，没有则打开。两次加锁之间
// 可能有并发调用先打开了 journal，此时关闭自己打开的、返回已登记的那个。
func (e *Engine) journalFor(workspaceKey string, store *index.Store) (*index.Journal, error) {
	e.mu.Lock()
	if journal, ok := e.journals[workspaceKey]; ok {
		e.mu.Unlock()
		return journal, nil
	}
	e.mu.Unlock()

	journal, err := index.OpenJournal(store, e.embedCfg.Dimension)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if existing, ok := e.journals[workspaceKey]; ok {
		e.mu.Unlock()
		_ = journal.Close()
		return existing, nil
	}
	e.journals[workspaceKey] = journal
	e.mu.Unlock()
	// 打开时跳过的坏数据、截掉的尾部与删除的临时文件写进日志：workspace_status
	// 里的同一说明在进程重启后就看不到了。
	if summary := journal.Repair().Summary(); summary != "" {
		e.logf("embedding journal %s: %s", store.JournalDir(), summary)
	}
	return journal, nil
}

// EngineID 实现 engine.Identifier，返回引擎标识。
func (e *Engine) EngineID() string {
	return engine.EngineLocalHybrid
}

// rejectProfileID 拒绝已删除的旧引擎 ACE 专用参数 provider_profile_id：
// local-hybrid 没有多 provider profile 路由，收到非空值即报错。
func rejectProfileID(ref engine.WorkspaceRef) error {
	if strings.TrimSpace(ref.ProviderProfileID) != "" {
		// 请求类错误：调用方可修复，daemon 返回 400 而不是 502。
		return engine.AsInvalidRequest(fmt.Errorf("provider_profile_id 仅适用于 legacy ACE 引擎；local-hybrid 不接受该参数（收到 %q）", ref.ProviderProfileID))
	}
	return nil
}

// resolveRoot 规范化工作区路径，返回规范根与索引子树的 workspaceKey：
// 目录名收敛为安全字符后，加上规范路径、路径类型与宿主 OS 的 sha256
// 前 12 位。
func (e *Engine) resolveRoot(dir string) (pathutil.WorkspaceRoot, string, error) {
	root, err := pathutil.ResolveWorkspaceRoot(dir)
	if err != nil {
		// 目录不存在或非法是调用方可修复的输入错误，daemon 返回 400。
		return pathutil.WorkspaceRoot{}, "", engine.AsInvalidRequest(err)
	}
	sum := sha256.Sum256([]byte(root.CanonicalPath + "\x00" + string(root.PathKind) + "\x00" + root.HostOS))
	key := sanitizeKey(filepath.Base(root.CanonicalPath)) + "-" + hex.EncodeToString(sum[:])[:12]
	return root, key, nil
}

// sanitizeKey 把目录名收敛为只含字母、数字、连字符与下划线的路径片段：
// 其余字符替换为下划线，空名用 ws，最长 32 字节。
func sanitizeKey(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "ws"
	}
	const maxLen = 32
	out := b.String()
	if len(out) > maxLen {
		out = out[:maxLen]
	}
	return out
}

// storeFor 返回该工作区的索引 Store，没有则创建目录结构。残留清理（未
// 完成的 staging 目录，即发布前的临时构建目录；不被任何 manifest 引用的
// segment）不在这里做，推迟到 acquireWriteLock 拿到跨进程写锁之后：没有
// 锁就清理，可能删掉另一个进程正在构建的产物。查询只读路径不触发清理。
func (e *Engine) storeFor(workspaceKey string) (*index.Store, error) {
	e.mu.Lock()
	if store, ok := e.stores[workspaceKey]; ok {
		e.mu.Unlock()
		return store, nil
	}
	e.mu.Unlock()

	cache, err := workspace.CurrentCacheSnapshot()
	if err != nil {
		return nil, err
	}
	store, err := index.NewStore(cache.Dir, cache.Namespace, workspaceKey, e.storeProfile)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if existing, ok := e.stores[workspaceKey]; ok {
		return existing, nil
	}
	e.stores[workspaceKey] = store
	return store, nil
}

// existingStore 返回该工作区在磁盘上已有的 Store；子树还不存在时返回 nil，不建
// 目录。workspace_status、repo_map 这类只读入口用它代替 storeFor：storeFor 经
// index.NewStore 建出 manifests、segments、staging 三个目录并把 Store 缓存进
// e.stores，对不存在或还没同步过的目录会留下空子树。这样的子树没有
// workspace.json，回收按“读不到源目录”保留；daemon 运行期间还因为在 e.stores
// 里被当成正在使用。
func (e *Engine) existingStore(workspaceKey string) (*index.Store, error) {
	e.mu.Lock()
	store, ok := e.stores[workspaceKey]
	e.mu.Unlock()
	if ok {
		return store, nil
	}
	cache, err := workspace.CurrentCacheSnapshot()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(index.StoreRoot(cache.Dir, cache.Namespace, workspaceKey, e.storeProfile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return e.storeFor(workspaceKey)
}

// workspaceDirError 在 path 不存在或不是目录时返回请求类错误（daemon 据此返回
// 400），否则返回 nil。os.Stat 跟随符号链接，链接指向不存在的目标同样按不存在
// 处理；没有读权限的目录 stat 能通过，交给扫描阶段按既有错误处理。
func workspaceDirError(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return engine.AsInvalidRequest(fmt.Errorf("workspace directory does not exist: %s", path))
	}
	if !info.IsDir() {
		return engine.AsInvalidRequest(fmt.Errorf("workspace path is not a directory: %s", path))
	}
	return nil
}

// acquireWriteLock 获取并缓存该工作区的跨进程写锁。已缓存的锁先复验仍
// 归自己持有：心跳超时后锁可能被其他进程接管。首次拿到锁后以所有者身份
// 清理残留 staging 与孤儿 segment，清理失败释放锁并报错。登记时发现引擎
// 已关闭或已有并发调用登记了锁，释放自己刚拿到的这把。
func (e *Engine) acquireWriteLock(workspaceKey string, store *index.Store) (*index.ProcessLock, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, errors.New("engine 已关闭")
	}
	if lock, ok := e.locks[workspaceKey]; ok {
		e.mu.Unlock()
		if err := e.verifyWriteLock(workspaceKey, lock); err != nil {
			return nil, err
		}
		return lock, nil
	}
	e.mu.Unlock()

	lock, err := index.AcquireLock(store)
	if err != nil {
		return nil, err
	}
	if err := store.CleanupStaging(); err != nil {
		lock.Release()
		return nil, fmt.Errorf("清理残留 staging: %w", err)
	}
	if err := store.CleanupOrphanSegments(); err != nil {
		lock.Release()
		return nil, fmt.Errorf("清理孤儿 segment: %w", err)
	}
	e.mu.Lock()
	if existing, ok := e.locks[workspaceKey]; ok {
		e.mu.Unlock()
		lock.Release()
		return existing, nil
	}
	if e.closed {
		e.mu.Unlock()
		lock.Release()
		return nil, errors.New("engine 已关闭")
	}
	e.locks[workspaceKey] = lock
	e.mu.Unlock()
	return lock, nil
}

// verifyWriteLock 验证本次作业取得的同一把锁；失效时回收本进程缓存，
// 返回错误让当前作业停止，后续新作业才允许重新获取并读取磁盘状态。
func (e *Engine) verifyWriteLock(workspaceKey string, lock *index.ProcessLock) error {
	if err := lock.Verify(); err != nil {
		// 失效对象不能继续跨构建复用；只摘除本次验证的对象，避免误删
		// 并发调用已经取得的新锁。当前调用仍失败，后续新作业再获取。
		e.mu.Lock()
		var journal *index.Journal
		if e.locks[workspaceKey] == lock {
			delete(e.locks, workspaceKey)
			journal = e.journals[workspaceKey]
			delete(e.journals, workspaceKey)
		}
		e.mu.Unlock()
		// 接管者可能改写 journal 文件或追加了已付费向量，旧句柄和
		// 偏移表不可复用。关闭只释放本进程句柄，不改写接管者的数据。
		if journal != nil {
			if closeErr := journal.Close(); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("关闭失锁后的 embedding journal: %w", closeErr))
			}
		}
		lock.Release()
		return err
	}
	return nil
}

// Sync 实现 engine.Service：同步工作区索引，阻塞到构建完成。
func (e *Engine) Sync(ctx context.Context, req engine.SyncRequest) (engine.Result, error) {
	res, manifest, err := e.syncWorkspaceOutcome(ctx, req.Workspace, true)
	if err != nil {
		return res, err
	}
	return res, e.syncPolicy(manifest)
}

// SyncBackground 实现 engine.BackgroundSyncer，与 Sync 走同一路径。
func (e *Engine) SyncBackground(ctx context.Context, req engine.SyncRequest) (engine.Result, error) {
	res, manifest, err := e.syncWorkspaceOutcome(ctx, req.Workspace, true)
	if err != nil {
		return res, err
	}
	return res, e.syncPolicy(manifest)
}

// migrationBlockedReason 是语义迁移受阻（见 siblingPaidStateFor）在同步结果与
// 检索横幅里的降级原因。
const migrationBlockedReason = "semantic-migration-blocked"

// syncPolicy 按 policyError 判定同步结果所描述 revision 的缺口：没有任何
// 向量、语义覆盖不足与迁移暂停原因，都取自该 revision 的 manifest
// （manifestGaps），不在返回后读跟踪器可能已被其他 revision 更新的状态。
// 结果的 DegradedReason 已由 revisionResult 带上同样的原因，迁移原因与恢复
// 步骤也在 workspace_status 的 semantic.last_error。
// revision 一个向量也没有时总是返回错误（这样的 revision 不能用于语义检索）；
// OPENACE_QUALITY_STRICT=on 时任何缺口都返回错误。revision 已照常发布、跟踪器
// 照常记为 ready，结果仍随错误返回，之后的检索与同步不受影响。未配置语义时
// 没有这类缺口。
func (e *Engine) syncPolicy(manifest *index.Manifest) error {
	if manifest == nil {
		return nil
	}
	return e.policyError(e.manifestGaps(manifest))
}

// buildCall 是同一工作区并发构建请求共享的执行体：同时只有一个构建在跑，
// 后到的调用加入等待并共享结果，多个 client 同时 sync 同一仓库不会把 CPU
// 与磁盘开销放大 N 倍。
type buildCall struct {
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	cancelled bool
	result    engine.Result
	// manifest 是 result 描述的 revision，Sync 据它判定迁移暂停原因。
	manifest *index.Manifest
	err      error
	// startedAt 是本构建的创建时刻。调用方只加入创建时刻晚于自身到达时刻
	// 的构建：更早创建的构建其扫描可能没有覆盖调用方到达前的写入，等它
	// 结束后重新循环，自建或加入新一轮，保证 Sync 返回的索引包含调用前
	// 的全部写入。
	startedAt time.Time
}

// errQueryBuildWait 表示查询等待在建索引超过了 OPENACE_QUERY_BUILD_WAIT
// 上界或调用方截止时间前的余量。构建继续在后台推进；调用方有旧 revision
// 时降级应答（原因 index-building），没有则报错。
var errQueryBuildWait = errors.New("query wait for index build exceeded")

// queryWaitMargin 是查询等待在调用方截止时间之前留出的余量：带构建进度的
// 错误要在截止前返回，调用方才收得到。
const queryWaitMargin = 2 * time.Second

// errFirstTouchRefresh 表示走了首触快路径：磁盘上的 revision 立即可服务，
// 真实同步已在后台进行；上层以 index-refreshing 原因用旧索引应答。
var errFirstTouchRefresh = errors.New("first touch refresh in background")

// firstTouchFastPath 判定是否走首触快路径，需要时启动后台同步。返回
// (errFirstTouchRefresh, true) 表示走快路径；本进程内最近一次已结束的刷新
// 失败时返回 (该次失败的原文错误, true)，上层按 stale-index 应答。条件：
// 本 daemon 生命周期内该工作区还没有成功同步过，且磁盘上的 revision 按现行
// 政策能作答（answerableRevision）。后台同步 goroutine 每个工作区最多一个
// （firstTouchKicks 登记），完成后清除登记；同步失败时下一次查询会再启动
// 一次，与内联同步失败后的重试一致，失败原因经状态的 last_error 可见，不会
// 一直静默用旧索引。
func (e *Engine) firstTouchFastPath(ref engine.WorkspaceRef) (error, bool) {
	root, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return nil, false
	}
	e.mu.Lock()
	_, synced := e.lastSyncOK[workspaceKey]
	failure, failed := e.refreshFailures[workspaceKey]
	e.mu.Unlock()
	if synced || !e.answerableRevision(ref, "index-refreshing") {
		return nil, false
	}
	// stat 快照装入了条目时，扫描只重新哈希停机期间变化的文件，第一次检索走普通流程
	// （扫描、按需 delta、有界等待），作答的就是当前内容，不必先用旧 revision 作答。
	if e.statSnapshotWarm(workspaceKey, root) {
		return nil, false
	}
	if _, running := e.firstTouchKicks.LoadOrStore(workspaceKey, struct{}{}); !running {
		go func() {
			defer e.firstTouchKicks.Delete(workspaceKey)
			defer func() {
				// 后台 goroutine 里的 panic（如引擎关闭期间的竞态）若不恢复会
				// 让整个 daemon 进程退出，这里只恢复 panic；同步失败本身不在
				// 此处理，由状态与下一次查询重新触发。
				_ = recover()
			}()
			_, _ = e.syncWorkspaceDetachable(context.Background(), ref, false)
		}()
	}
	if failed {
		return errors.New(failure), true
	}
	return errFirstTouchRefresh, true
}

// syncWorkspaceForQuery 是查询路径的同步入口，依次尝试：
//   - 新鲜度窗口内：直接用现有 revision 应答，不扫描。
//   - 首触快路径（未开严格档）：返回
//     errFirstTouchRefresh（最近一次刷新失败时返回该次失败的错误），上层
//     用磁盘上的旧 revision 应答，同步在后台进行。
//   - 等待上界取 OPENACE_QUERY_BUILD_WAIT 与调用方截止时间减去
//     queryWaitMargin 中较早的一个：分片等待，到界后返回 errQueryBuildWait，
//     错误文本带构建进度与环境变量名。
//   - 上界为 0 且调用方没有截止时间：等到构建完成。
//   - 任何情况下查询离开都不取消构建。
func (e *Engine) syncWorkspaceForQuery(ctx context.Context, ref engine.WorkspaceRef) (engine.Result, error) {
	// 新鲜度窗口只作用于查询期的内联同步；显式 Sync 每次都真实扫描，
	// 编辑后 sync 立即可见，不受窗口影响。
	if e.freshnessWindow > 0 {
		if res, ok := e.freshnessShortcut(ref); ok {
			return res, nil
		}
	}
	// 首触快路径。进程重启后 lastSyncOK 为空，而磁盘上的 revision 依旧可
	// 服务；改动前首次查询要内联全量扫描，大仓实测阻塞 43.6 秒（gradle
	// 仓库 2.9 万文件）之后才用本就在盘上的 revision 应答。现在：该工作区
	// 尚无成功同步且有可服务 revision 时，立即返回 errFirstTouchRefresh
	// 让上层用旧 revision 应答（原因 index-refreshing，进 [DEGRADED] 横幅；
	// 本进程最近一次刷新失败时返回该次失败的错误，原因为 stale-index），
	// 同时后台启动一次真实同步；同步成功后 lastSyncOK 置位，本路径不再
	// 触发。不走的情况：显式 Sync；没有任何 revision 的工作区；磁盘上的
	// revision 不能作答（例如首次构建中途重启留下的、没有向量的词法中间
	// revision）；严格档（它会把任何降级原因判为违规，走快路径只会必然报错）。
	if !e.qualityStrict {
		if err, ok := e.firstTouchFastPath(ref); ok {
			return engine.Result{}, err
		}
	}
	// 等待上界取 OPENACE_QUERY_BUILD_WAIT 与调用方截止时间减去 queryWaitMargin
	// 中较早的一个。MCP 工具调用带 110 秒截止时间（daemon 模式经请求头传给
	// daemon）。上界为 0 或长于截止时间时，改动前查询一直等到截止，调用方只
	// 看到 context deadline exceeded、看不到构建进度，而且只有这个查询在等的
	// 构建会随它离开被取消。现在查询离开一律不取消构建；没有截止时间且上界
	// 为 0 时才一直等到构建完成。
	budget := e.queryBuildWait
	if callerDeadline, ok := ctx.Deadline(); ok {
		if limit := time.Until(callerDeadline) - queryWaitMargin; budget <= 0 || limit < budget {
			budget = max(limit, time.Nanosecond)
		}
	} else if budget <= 0 {
		return e.syncWorkspaceDetachable(ctx, ref, false)
	}
	// 分片等待：把预算切成 buildWaitSlice 长的片，每片结束核对构建 ETA。
	// ETA 超出剩余预算且有旧 revision 可答时立即返回，让上层用旧索引降级
	// 应答，不再等满整个预算。ETA 未知（首批尚未完成）或没有旧 revision
	// 时与整段等待行为一致。
	deadline := time.Now().Add(budget)
	for {
		// 进入等待前与每个等待片结束时核对：在建构建是重型构建（排队或进行中，见
		// heavy_build.go）且有可服务 revision 时不再等，先用已有索引作答。大仓全量构建要
		// 几分钟到几十分钟，普通 delta 的有界等待不受影响。
		if reason := e.heavyBuildWaitReason(ref); reason != "" && e.hasServableRevision(ref) {
			return engine.Result{}, e.queryBuildWaitError(ref, reason+"，先用已有索引作答，构建继续后台推进")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return engine.Result{}, e.queryBuildWaitError(ref, fmt.Sprintf("等待 %s 后返回(%s=%s,调用方截止时间也限制等待),构建继续后台推进", budget.Round(time.Millisecond), EnvQueryBuildWait, e.queryBuildWait))
		}
		slice := e.buildWaitSlice
		if slice <= 0 || slice > remaining {
			slice = remaining
		}
		waitCtx, cancel := context.WithTimeout(ctx, slice)
		res, err := e.syncWorkspaceDetachable(waitCtx, ref, false)
		// waitCtx.Err() 必须在 cancel() 之前读取：cancel 之后它已非 nil，
		// 原写法把非超时的真实构建错误也当成超时进入重试循环，直到预算
		// 耗尽后用 index-building 的措辞包装，路径不存在这类错误要等 40 秒
		// 才返回，而且看不到真实原因。
		waitExpired := waitCtx.Err() != nil
		cancel()
		if err == nil || ctx.Err() != nil || !waitExpired {
			// 拿到结果、调用方取消、或非超时的真实构建错误：原样返回。
			return res, err
		}
		if eta := e.buildETASeconds(ref); eta > 0 && time.Duration(eta)*time.Second > time.Until(deadline) && e.answerableRevision(ref, "index-building") {
			return engine.Result{}, e.queryBuildWaitError(ref, fmt.Sprintf("构建 ETA 超出 %s=%s 预算,提前以既有索引应答,构建继续后台推进", EnvQueryBuildWait, e.queryBuildWait))
		}
	}
}

// queryBuildWaitError 构造 errQueryBuildWait 族错误：带构建进度快照与
// suffix 里的处置提示；上层按有无 revision 决定降级或报错。
func (e *Engine) queryBuildWaitError(ref engine.WorkspaceRef, suffix string) error {
	progress := ""
	if _, workspaceKey, err := e.resolveRoot(ref.DirectoryPath); err == nil {
		progress = e.buildProgressLabel(workspaceKey)
	}
	return fmt.Errorf("%w: index still building (%s); %s", errQueryBuildWait, progress, suffix)
}

// buildETASeconds 读取在建构建的嵌入 ETA 估算（秒），没有进度信息返回 0。
func (e *Engine) buildETASeconds(ref engine.WorkspaceRef) int {
	_, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return 0
	}
	e.mu.Lock()
	tracker := e.statuses[workspaceKey]
	e.mu.Unlock()
	if tracker == nil {
		return 0
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	_, eta := tracker.embedRateETALocked(time.Now().UTC())
	return eta
}

// hasServableRevision 报告该工作区是否已有能取得句柄的 revision，不判断它能否
// 按现行政策作答。只供重型构建的提前返回使用：重型构建要几分钟到几十分钟，
// 等满上限也等不到结果，现有 revision 能作答时立即降级作答，不能作答时立即
// 返回带构建进度的错误，都比等满上限再返回好。
func (e *Engine) hasServableRevision(ref engine.WorkspaceRef) bool {
	_, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return false
	}
	handle, err := e.acquireHandle(workspaceKey)
	if err != nil {
		return false
	}
	e.releaseHandle(handle)
	return true
}

// answerableRevision 报告该工作区现有 revision 能否按现行政策作答：能取得句柄，
// 而且以它作答时带上的原因 reason（index-building 或 index-refreshing）与它的
// manifest 已能说明的缺口（manifestGaps）都不被 policyError 拒绝，与检索最后
// 的判定是同一套规则。
// ETA 提前放弃等待与首触快路径只在它为真时生效。没有 revision 时提前放弃只是
// 把错误提前返回；首次构建先发布的词法中间 revision 没有向量，配置了 embedding
// 时一定被拒绝，按它放弃等待同样只是提前报错，而小仓首建本来能在上限内等到
// 结果（2026-11-09 生产实例：4,257 个 chunk 的新工作区，检索第 10 秒报
// semantic-index-empty，构建在第 38.7 秒完成，上限 40 秒）。
func (e *Engine) answerableRevision(ref engine.WorkspaceRef, reason string) bool {
	_, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return false
	}
	handle, err := e.acquireHandle(workspaceKey)
	if err != nil {
		return false
	}
	defer e.releaseHandle(handle)
	gaps := append([]qualityGap{{reason: reason}}, e.manifestGaps(handle.manifest)...)
	if e.semanticEnabled() && !handle.manifest.SemanticComplete() {
		if low := lowCoverageGap(handle.manifest, coverageListing(handle.manifest)); low != nil {
			gaps = append(gaps, *low)
		}
	}
	return e.policyError(gaps) == nil
}

// buildProgressLabel 把构建进度快照格式化为错误文本里的一段：阶段、已嵌
// 与待嵌 chunk 数；有嵌入速率时附速率与 ETA，等待方能看出构建是否在
// 推进以及大约多久完成。
func (e *Engine) buildProgressLabel(workspaceKey string) string {
	e.mu.Lock()
	tracker := e.statuses[workspaceKey]
	e.mu.Unlock()
	if tracker == nil {
		return "stage=unknown"
	}
	tracker.mu.Lock()
	label := fmt.Sprintf("stage=%s embedded=%d pending=%d", tracker.stage, tracker.embedDone, tracker.embedPending)
	if rate, eta := tracker.embedRateETALocked(time.Now().UTC()); rate > 0 {
		label += fmt.Sprintf(" rate=%d/min", rate)
		if eta > 0 {
			label += fmt.Sprintf(" eta=%s", (time.Duration(eta) * time.Second).Round(time.Second))
		}
	}
	tracker.mu.Unlock()
	// 重型构建的排队情况要读名额文件，放在释放跟踪器锁之后。
	return label + e.heavyProgressLabel(workspaceKey)
}

func (e *Engine) syncWorkspace(ctx context.Context, ref engine.WorkspaceRef) (engine.Result, error) {
	return e.syncWorkspaceDetachable(ctx, ref, true)
}

// freshnessShortcut 在新鲜度窗口内用当前 revision 直接应答，只供查询期的
// 内联同步使用，显式 Sync 不经此路。判断依据是 lastSyncOK 记下的最近一次
// 成功构建的开始时刻，距今不足窗口才跳过扫描；该次扫描在这个时刻之后进行，
// 此前完成的写入都在扫描范围内。失败不会刷新或删除该时间，窗口内仍可能返回
// 旧索引。
func (e *Engine) freshnessShortcut(ref engine.WorkspaceRef) (engine.Result, bool) {
	_, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return engine.Result{}, false
	}
	e.mu.Lock()
	last, ok := e.lastSyncOK[workspaceKey]
	e.mu.Unlock()
	if !ok || time.Since(last) >= e.freshnessWindow {
		return engine.Result{}, false
	}
	handle, herr := e.acquireHandle(workspaceKey)
	if herr != nil {
		return engine.Result{}, false
	}
	manifest := handle.manifest
	e.releaseHandle(handle)
	return e.revisionResult(manifest, manifest), true
}

// syncWorkspaceDetachable 是查询与内部调用使用的同步入口，返回值见
// syncWorkspaceOutcome，只是不带 manifest。
func (e *Engine) syncWorkspaceDetachable(ctx context.Context, ref engine.WorkspaceRef, cancelOnLeave bool) (engine.Result, error) {
	res, _, err := e.syncWorkspaceOutcome(ctx, ref, cancelOnLeave)
	return res, err
}

// syncWorkspaceOutcome 是全部同步入口的共同实现，返回同步结果与它描述的
// revision 的 manifest（出错时为 nil）。cancelOnLeave=false 供有界查询等待
// 使用：等待者超时离开时不递减 waiters，构建不会因为查询放弃等待而被取消；
// 有界等待的意义就是查询先返回、构建继续。
func (e *Engine) syncWorkspaceOutcome(ctx context.Context, ref engine.WorkspaceRef, cancelOnLeave bool) (engine.Result, *index.Manifest, error) {
	if err := rejectProfileID(ref); err != nil {
		return engine.Result{}, nil, err
	}
	// 路径不存在或不是目录的请求在入口就按请求类错误返回。改动前这类
	// 请求进入构建失败加有界等待，用户等 40 秒后得到 index-building 措辞
	// 的 502，真实原因藏在 stage=failed 里。os.Stat 跟随符号链接，链接指向
	// 不存在的目标同样按不存在处理；没有读权限的目录 stat 能通过，交给
	// 扫描阶段按既有错误处理。
	if err := workspaceDirError(ref.DirectoryPath); err != nil {
		return engine.Result{}, nil, err
	}
	root, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return engine.Result{}, nil, err
	}
	arrival := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return engine.Result{}, nil, err
		}
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return engine.Result{}, nil, errors.New("local-hybrid 引擎已关闭")
		}
		if call, ok := e.inflight[workspaceKey]; ok {
			// 只加入创建时刻晚于自身到达时刻的构建。更早的构建其扫描可能
			// 没有覆盖调用方到达前的写入：等它结束后重新循环，下一轮构建
			// 的创建时刻必然晚于 arrival（写入早于到达，到达早于新构建，
			// 新构建早于新扫描），写入一定被覆盖；同一波并发调用方在第二
			// 轮正常加入，两轮即收敛，不会无限放大构建次数。已取消的构建
			// 同样等它结束再重试。
			if call.cancelled || call.startedAt.Before(arrival) {
				done := call.done
				e.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return engine.Result{}, nil, ctx.Err()
				}
			}
			call.waiters++
			e.mu.Unlock()
			return e.waitBuild(ctx, workspaceKey, call, cancelOnLeave)
		}
		runCtx, cancel := context.WithCancel(context.Background())
		call := &buildCall{done: make(chan struct{}), cancel: cancel, waiters: 1, startedAt: time.Now()}
		e.inflight[workspaceKey] = call
		e.mu.Unlock()

		go func() {
			result, manifest, err := e.runBuild(runCtx, root, workspaceKey)
			if err == nil {
				e.mu.Lock()
				e.lastSyncOK[workspaceKey] = call.startedAt
				delete(e.refreshFailures, workspaceKey)
				e.mu.Unlock()
				e.maybeSaveStatSnapshot(workspaceKey, nil, false)
			} else if !errors.Is(err, context.Canceled) {
				e.mu.Lock()
				e.refreshFailures[workspaceKey] = sanitizeError(err)
				e.mu.Unlock()
			}
			call.result, call.manifest, call.err = result, manifest, err
			// 先在锁内摘除表项（核对确是本 call）再 close(done)：若先
			// close，等待者会看到 done 已关闭而表里仍是本 call，进入忙转。
			e.mu.Lock()
			if e.inflight[workspaceKey] == call {
				delete(e.inflight, workspaceKey)
			}
			e.mu.Unlock()
			close(call.done)
		}()
		return e.waitBuild(ctx, workspaceKey, call, cancelOnLeave)
	}
}

// waitBuild 等待共享构建完成。cancelOnLeave=true 时最后一个等待者取消即
// 中止构建；有界查询等待传 false，离开时不记账，构建不会因为查询超时被
// 取消，Close 仍会强停它。
func (e *Engine) waitBuild(ctx context.Context, workspaceKey string, call *buildCall, cancelOnLeave bool) (engine.Result, *index.Manifest, error) {
	select {
	case <-call.done:
		return call.result, call.manifest, call.err
	case <-ctx.Done():
	}
	// ctx 取消后再查一次 done：构建恰在此刻完成的有效结果不因取消竞态
	// 被丢弃。
	select {
	case <-call.done:
		return call.result, call.manifest, call.err
	default:
	}
	if !cancelOnLeave {
		return engine.Result{}, nil, ctx.Err()
	}
	e.mu.Lock()
	// 递减前核对表里仍是本 call：本 call 已被摘除时不再记账，否则 waiters
	// 变成负数会误取消后续构建。
	if e.inflight[workspaceKey] == call {
		call.waiters--
		if call.waiters <= 0 && !call.cancelled {
			call.cancelled = true
			call.cancel()
		}
	}
	e.mu.Unlock()
	return engine.Result{}, nil, ctx.Err()
}

// WorkspaceChanged 实现 engine.ChangeDetector：对比当前文件集与内容身份和
// active manifest 的差异，没有 revision 视为已变化。内容未变时语义缺口也
// 算需要同步：向量待修复，或覆盖不完整且 provider 熔断器不在退避期；
// 退避期内返回未变化，否则 watcher 每个周期都会触发一次注定失败的重建。
func (e *Engine) WorkspaceChanged(ctx context.Context, ref engine.WorkspaceRef) (bool, error) {
	if err := rejectProfileID(ref); err != nil {
		return false, err
	}
	root, workspaceKey, err := e.resolveRoot(ref.DirectoryPath)
	if err != nil {
		return false, err
	}
	store, err := e.storeFor(workspaceKey)
	if err != nil {
		return false, err
	}
	manifest, _, err := store.ResolveUsable()
	if err != nil {
		if errors.Is(err, index.ErrNoUsableRevision) {
			return true, nil
		}
		return false, err
	}
	assets, err := workspace.FileAssetSource{Cache: e.statCacheFor(workspaceKey, root)}.Load(ctx, root.CanonicalPath)
	if err != nil {
		return false, err
	}
	if len(assets) != len(manifest.Files) {
		return true, nil
	}
	for _, asset := range assets {
		entry, ok := manifest.Files[asset.RelPath]
		if !ok || entry.ContentHash != asset.BlobName {
			return true, nil
		}
	}
	// 内容未变：语义缺口也是需要同步的信号，watcher 借此触发向量补齐或
	// 修复；provider 退避期间返回未变化，避免每个周期重复触发重建。
	if e.semanticEnabled() {
		if e.vectorRepairPending(workspaceKey) {
			return true, nil
		}
		if !manifest.SemanticComplete() && e.embedClient.CircuitSnapshot().State != "backoff" {
			return true, nil
		}
	}
	return false, nil
}

// Close 实现 engine.Lifecycle：先标记关闭、取消在途构建，再关闭没有引用的
// 索引句柄。仍被查询持有的句柄标记退役，由 releaseHandle 在引用归零时
// 关闭。随后等待构建 goroutine 退出，避免它继续写 journal 时关闭写句柄。
// 等待受调用方 ctx 限制，超时即返回；构建全部退出后关闭 journal，最后
// 释放跨进程写锁。
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	if !e.closed {
		close(e.gcStop)
	}
	e.closed = true
	var inflight []*buildCall
	for _, call := range e.inflight {
		if !call.cancelled {
			call.cancelled = true
			call.cancel()
		}
		inflight = append(inflight, call)
	}
	var firstErr error
	for revision, handle := range e.handles {
		handle.retired = true
		if handle.refs == 0 {
			if err := handle.lex.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
			handle.closeContentFiles()
			handle.releaseVectorIndexes()
			delete(e.handles, revision)
		}
	}
	// 发布时为各工作区留下的向量段引用一并释放；closed 已置位，此后的发布收尾不会
	// 再留新的引用（retainActiveVectorSegments）。
	e.vectorMu.Lock()
	var retainedKeys []string
	for workspaceKey, keys := range e.vectorRetained {
		retainedKeys = append(retainedKeys, keys...)
		delete(e.vectorRetained, workspaceKey)
	}
	e.vectorMu.Unlock()
	e.releaseVectorSegments(retainedKeys)
	// 分段元数据缓存只服务后续打开的句柄，引擎关闭后不会再有新句柄，随之释放。
	e.segmentMetaMu.Lock()
	e.segmentMetaCache = nil
	e.segmentMetaMu.Unlock()
	journals := make([]*index.Journal, 0, len(e.journals))
	for key, journal := range e.journals {
		journals = append(journals, journal)
		delete(e.journals, key)
	}
	locks := make(map[string]*index.ProcessLock, len(e.locks))
	for key, lock := range e.locks {
		locks[key] = lock
		delete(e.locks, key)
	}
	e.mu.Unlock()

	// 等待构建 goroutine 退出，等待上限由调用方 ctx 决定；超时即返回，
	// 剩余步骤不再执行。
	for _, call := range inflight {
		select {
		case <-call.done:
		case <-ctx.Done():
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			return firstErr
		}
	}
	// journal 在构建退出后再关闭：构建期间可能正持有它的写句柄。
	for _, journal := range journals {
		if err := journal.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	// 构建都已退出、写锁还在手里：保存条目有变化的 stat 快照，下次启动的第一次扫描
	// 不必重新哈希全部文件。
	for key, lock := range locks {
		e.maybeSaveStatSnapshot(key, lock, true)
	}
	// 写锁最后释放，此后其他进程可以立即接管构建所有权。
	for _, lock := range locks {
		lock.Release()
	}
	// 构建都已退出，不会再追加共享向量库，关闭本进程的段文件。
	e.sharedMu.Lock()
	if e.shared != nil {
		if err := e.shared.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		e.shared = nil
	}
	e.sharedMu.Unlock()
	return firstErr
}
