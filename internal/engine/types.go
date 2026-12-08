package engine

import (
	"fmt"
	"time"

	"github.com/AoManoh/openace-mcp/internal/runtimeinfo"
)

// DaemonIdentityChangedMarker 是 wrapper/daemon 身份冲突硬错的文本契约
// 单点(internal/daemon.validateServedBy 构造,internal/mcp 升级自愈
// handoff 识别;known-issue #13/T2)。
const DaemonIdentityChangedMarker = "daemon identity changed during this MCP session"

// IndexStage 表示工作区索引生命周期所处阶段。
type IndexStage string

const (
	IndexStageIdle          IndexStage = "idle"
	IndexStageScanning      IndexStage = "scanning"
	IndexStageReconciling   IndexStage = "reconciling"
	IndexStageUploading     IndexStage = "uploading"
	IndexStageCheckpointing IndexStage = "checkpointing"
	IndexStageReady         IndexStage = "ready"
	IndexStageFailed        IndexStage = "failed"

	// local-hybrid 引擎的构建阶段（发现阶段复用 IndexStageScanning）。
	// IndexStageQueued 是重型构建扫描完成后等待跨进程名额（见 WorkspaceStatus.HeavyBuild）。
	IndexStageQueued     IndexStage = "queued"
	IndexStageChunking   IndexStage = "chunking"
	IndexStageEmbedding  IndexStage = "embedding"
	IndexStageIndexing   IndexStage = "indexing"
	IndexStagePublishing IndexStage = "publishing"
)

// SyncReason 表示一次同步的触发来源。
type SyncReason string

const (
	SyncReasonManual     SyncReason = "manual"
	SyncReasonRetrieval  SyncReason = "retrieval"
	SyncReasonBackground SyncReason = "background"
)

// Result 是同步与检索共享的通用结果载体。
//
// 字段名与 JSON 形状迁移自 workspace.Result，保持既有 daemon HTTP 与任务
// 快照的 wire 兼容（未加 tag 的字段沿用 Go 默认键名，属于既有格式，不得
// 追加 tag 改变）。IndexRevision/Engine 是通用引擎字段：legacy ACE 路径
// 不填充（omitempty 保证 wire 不变），由后续本地引擎实现填充。
type Result struct {
	Text              string
	ProviderProfileID string `json:"provider_profile_id,omitempty"`
	CheckpointID      string
	IndexRevision     string `json:"index_revision,omitempty"`
	Engine            string `json:"engine,omitempty"`
	FileCount         int
	Uploaded          int
	Added             int
	// Deleted 是一次同步前后索引文件集合中被移除的路径数，包括改为忽略或
	// 不再收录的文件；被改写文件的旧片段不算删除文件；没有发布新 revision
	// 与首次构建为 0。检索结果只在同步与查询是同一 revision 时沿用该值。
	Deleted     int
	MultiStatus *MultiRetrievalStatus `json:"multi_status,omitempty"`
	ServedBy    *runtimeinfo.ServedBy `json:"served_by,omitempty"`

	// 检索状态字段。模式由每次成功请求明确填写，未适用的可选字段省略。

	// RetrievalMode 在检索结果中是本次实际执行的链路：lexical / hybrid /
	// hybrid+rerank / lexical+rerank，纯词法成功也显式为 lexical。在同步结果
	// 中是所返回 revision 已建立的检索能力：没有语义或没有向量为 lexical，
	// 有向量为 hybrid，不表示执行过查询或精排。
	RetrievalMode string `json:"retrieval_mode,omitempty"`
	// DegradedReason 非空表示结果处于降级（逗号分隔的稳定原因 token；
	// 文本首行同步携带 [DEGRADED] 横幅）。
	DegradedReason string `json:"degraded_reason,omitempty"`
	// SemanticCoverage 是语义索引覆盖率（如 "87%"；语义路未配置时为空）。
	SemanticCoverage string `json:"semantic_coverage,omitempty"`
	// UncoveredFiles 是所服务 revision 里还有 chunk 没有向量（也没有被
	// provider 拒绝）的文件，按路径排序，最多 50 个。语义检索没有覆盖它们，
	// 只能经融合中的词法部分命中；覆盖完整时为空。
	UncoveredFiles []string `json:"uncovered_files,omitempty"`
	// UncoveredFilesTotal 是这类文件的总数；超过 50 个时 UncoveredFiles 只列
	// 前 50 个，正文 [COVERAGE] 行另写其余文件所在的目录。
	UncoveredFilesTotal int `json:"uncovered_files_total,omitempty"`
	// ProviderRejectedFiles 是含被 provider 永久拒绝 chunk 的文件，按路径
	// 排序，最多列 50 个。这些 chunk 不计入覆盖率分母，只能经词法部分命中。
	ProviderRejectedFiles []string `json:"provider_rejected_files,omitempty"`
	// IndexFreshness 是正文 [INDEX] 行的结构化形式：用旧 revision 降级作答
	// （降级原因含 index-building、index-refreshing 或 stale-index）时说明所用
	// 快照与磁盘的差距，其余情况省略。
	IndexFreshness *IndexFreshness `json:"index_freshness,omitempty"`

	// —— 方案④ quality-strict 可机读质量字段（2026-08-02;omitempty,
	// legacy 与纯词法路径不填充,wire 不变）——

	// RerankSent 是实际送审精排的候选数（rerank 未配置或未生效时为 0）。
	RerankSent int `json:"rerank_sent,omitempty"`
	// QueryPlan 是路由分立查询规划的可审计记录(方案 -13):触发时为
	// 词法路实际使用的结构 token 变体(零命中回退时追加 " fallback=original"),
	// 未触发为空——原查询本身永不被改写或丢弃(调研护栏 7/8)。
	QueryPlan string `json:"query_plan,omitempty"`
	// EmbeddingProfile 是语义路身份短指纹（provider/model/dimension）。
	EmbeddingProfile string `json:"embedding_profile,omitempty"`
	// BuildMode 是本次 sync 的构建形态与成因(灰度反馈四 §6.1:重建
	// 原因不可见时调用方只能从进度条反猜):"delta"、"delta:merge-small-segments"
	// (段数达到阈值时只把小段与本次变更合并成一个新段,大段不重写)或
	// "full:<first-build|lexical-selfheal|vector-repair|schema-upgrade|
	// compaction-segments|compaction-garbage|semantic-fill>";no-op 不
	// 发布时为空。semantic-fill 表示为补齐前一 revision 的语义缺口走全量:
	// 内容没变时,或内容有变化而缺口这次能补时(provider 不在退避期、没有
	// 迁移暂停原因、该工作区没有处于内容变化时暂停全量补缺)。加性 omitempty。
	BuildMode string `json:"build_mode,omitempty"`
	// CrossProfileReused 是本次构建从同 workspace 兼容旧 profile 子树
	// 自动复用的唯一向量键数。升级成本透明;0 省略。
	CrossProfileReused int `json:"cross_profile_reused,omitempty"`
	// SharedReused 是本次构建从共享向量库（同一 embedding 身份下其他工作区
	// 付过费的向量）复用的唯一向量键数；0 省略。
	SharedReused int `json:"shared_reused,omitempty"`
	// Timings 是检索阶段耗时分解(框架 18.3/灰度候选 (e):热检索
	// 13.1s 无法归因是 sync、embed、rerank 还是渲染)。检索路径恒填,
	// sync 路径为空;加性 omitempty。
	Timings *RetrievalTimings `json:"timings,omitempty"`
	// Hits 是结构化命中清单(框架 18.2/S2):每个合并后候选块一条,
	// 含 shown 标记——"候选存在但没交给调用方"从此机器可读,调用方
	// 可对未展示 hit 定向 Read 续取。加性 omitempty,检索路径填充。
	Hits []Hit `json:"hits,omitempty"`
	// Display 是展示统计(候选块/实展块/实展文件/是否截断)。
	Display *DisplayStats `json:"display,omitempty"`
}

// IndexFreshness 说明一次降级作答所用的索引快照落后磁盘多少。清单来自最近一次
// 完成的扫描：扫描时刻之后的改动不在其中。
type IndexFreshness struct {
	// SnapshotRevision 与 PublishedAt 是本次作答所用的 revision 及其发布时刻
	// （manifest 没有记录发布时刻时省略）。
	SnapshotRevision string     `json:"snapshot_revision"`
	PublishedAt      *time.Time `json:"published_at,omitempty"`
	// PendingKnown 为 true 时，ScannedAt 是清单所依据的扫描完成时刻，
	// PendingCount 是那次扫描看到的、相对快照新增、修改或删除的文件总数，
	// PendingFiles 按路径排序、最多 50 个。为 false 时还不知道哪些文件有改动：
	// 扫描尚未完成（ScanStartedAt 是进行中扫描的开始时刻，还没开始时省略）、
	// 扫描失败，或最近一次扫描比对的不是这个 revision。
	PendingKnown  bool          `json:"pending_known"`
	ScannedAt     *time.Time    `json:"scanned_at,omitempty"`
	ScanStartedAt *time.Time    `json:"scan_started_at,omitempty"`
	PendingCount  int           `json:"pending_count"`
	PendingFiles  []PendingFile `json:"pending_files,omitempty"`
}

// PendingFile 是快照之后磁盘上有改动的一个文件；Change 为 added、modified 或
// deleted。
type PendingFile struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}

// Hit 是单个检索命中的结构化引用(合并后块粒度,与正文 header 同源)。
type Hit struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Symbol    string `json:"symbol,omitempty"`
	// Rank 是融合(+精排)后的展示序(1 起);Shown 表示正文实际包含
	// 该块内容(paths 模式=头行已列出)。
	Rank  int  `json:"rank"`
	Shown bool `json:"shown"`
	// Reranked 表示该块进入精排窗口并被 rerank provider 打分,
	// RerankScore 是 provider 返回的相关度(仅 Reranked 时有值);
	// Source 是融合来源(lexical/dense/both)。三者为逐条可观测字段,
	// 让调用方分辨精排头部与按融合原序附回的尾部、判断单条命中的
	// 置信来源;不参与排序。
	Reranked    bool    `json:"reranked,omitempty"`
	RerankScore float64 `json:"rerank_score,omitempty"`
	Source      string  `json:"source,omitempty"`
	// Kind 是按路径规则判定的产物类型(code/tests/docs),让调用方看见
	// SearchRequest.ArtifactKind 分组所依据的分类结果;误分只影响分组次序。
	Kind string `json:"kind,omitempty"`
}

// DisplayStats 是单次检索的展示完整性统计(框架 18.2)。检索结果不再按
// 字节预算截断:ShownBlocks 恒等于 CandidateBlocks,FullBlocks 是其中带
// 正文的块数(其余只有头行);Truncated 仅 repo_map 的地图预算仍会置位。
type DisplayStats struct {
	CandidateBlocks int  `json:"candidate_blocks"`
	ShownBlocks     int  `json:"shown_blocks"`
	FullBlocks      int  `json:"full_blocks,omitempty"`
	ShownFiles      int  `json:"shown_files"`
	Truncated       bool `json:"truncated"`
}

// RetrievalTimings 是单次检索各阶段耗时(毫秒)。SyncMs 含查询前置
// (内联同步/有界等待/句柄获取);QueryEmbedMs/VectorMs 仅语义路;
// FuseMs 为 RRF 融合本体;RenderMs 含合并与预算渲染。
//
// VectorLoadMs 是本次检索为所用 revision 加载向量段的耗时:映射向量文件并整读
// 校验 checksum,耗时随向量文件大小增长(24 万个 1024 维向量约 940 MiB,文件页都在
// 内存里时实测 0.75 至 1 秒,不在内存里时更久)。只有某个 revision 的第一次语义
// 检索需要加载,且只加载段缓存里没有的分段;同一 revision 的后续检索为 0。它单独
// 成项,各分项之和才与 TotalMs 对得上。
type RetrievalTimings struct {
	SyncMs       int64 `json:"sync_ms"`
	LexicalMs    int64 `json:"lexical_ms"`
	QueryEmbedMs int64 `json:"query_embed_ms,omitempty"`
	VectorLoadMs int64 `json:"vector_load_ms,omitempty"`
	VectorMs     int64 `json:"vector_ms,omitempty"`
	FuseMs       int64 `json:"fuse_ms,omitempty"`
	RerankMs     int64 `json:"rerank_ms,omitempty"`
	RenderMs     int64 `json:"render_ms"`
	TotalMs      int64 `json:"total_ms"`
	// RerankAttempts 是本次精排实际发出的请求次数（含重试）；
	// RerankRetryWaitMs 是两次尝试之间等待的总时长；RerankAttemptMs 是最长
	// 一次尝试的耗时。三者用来区分精排慢是服务商单次响应慢还是客户端在重试。
	RerankAttempts    int   `json:"rerank_attempts,omitempty"`
	RerankRetryWaitMs int64 `json:"rerank_retry_wait_ms,omitempty"`
	RerankAttemptMs   int64 `json:"rerank_attempt_ms,omitempty"`
}

// Summary 输出一行人类可读的结果摘要，供 MCP 工具文本渲染使用。
// local-hybrid 无 checkpoint 概念，以 revision 口径输出（Stage 4 D8/S19，
// 文案变化仅影响实验性引擎，e2e golden 同步更新并在阶段记录声明）。
func (r Result) Summary() string {
	if r.Engine == EngineLocalHybrid && r.CheckpointID == "" {
		summary := fmt.Sprintf("revision=%s files=%d added_chunks=%d deleted=%d", r.IndexRevision, r.FileCount, r.Added, r.Deleted)
		// 构建形态外显(灰度反馈四 §6.1):delta/full 及其成因直说,
		// 调用方不再从进度与计数反猜"是否被全量重建"。
		if r.BuildMode != "" {
			summary += " build=" + r.BuildMode
		}
		if r.CrossProfileReused > 0 {
			summary += fmt.Sprintf(" cross_profile_reused=%d", r.CrossProfileReused)
		}
		if r.SharedReused > 0 {
			summary += fmt.Sprintf(" shared_reused=%d", r.SharedReused)
		}
		// P8:同步面的语义覆盖如实外显(覆盖率恒随语义路携带;降级原因
		// 仅缺口时出现),direct/daemon 两形态同文案。
		if r.SemanticCoverage != "" {
			summary += " semantic_coverage=" + r.SemanticCoverage
		}
		if r.DegradedReason != "" {
			summary += " degraded=" + r.DegradedReason
		}
		return summary
	}
	if r.ProviderProfileID != "" {
		return fmt.Sprintf("provider_profile_id=%s checkpoint=%s files=%d uploaded=%d added=%d deleted=%d", r.ProviderProfileID, r.CheckpointID, r.FileCount, r.Uploaded, r.Added, r.Deleted)
	}
	return fmt.Sprintf("checkpoint=%s files=%d uploaded=%d added=%d deleted=%d", r.CheckpointID, r.FileCount, r.Uploaded, r.Added, r.Deleted)
}

// SemanticStatus 描述 local-hybrid 语义路与精排 provider 的运行状态
// （Stage 3；整块 omitempty，legacy ACE 与纯词法零配置路径不出现，暗坑
// K34）。所有字段不含凭据（暗坑 K21）。
type SemanticStatus struct {
	// Enabled 为 false 时语义路未启用，DisabledReason 解释原因（off/缺 key）。
	Enabled        bool   `json:"enabled"`
	DisabledReason string `json:"disabled_reason,omitempty"`

	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Dimension int    `json:"dimension,omitempty"`

	// Coverage 是 active revision 的语义覆盖率（如 "87%"）；
	// CoveredChunks/TotalChunks 是其分子分母（暗坑 K31）。
	Coverage      string `json:"coverage,omitempty"`
	CoveredChunks int    `json:"covered_chunks,omitempty"`
	TotalChunks   int    `json:"total_chunks,omitempty"`
	// RejectedChunks 是被拒绝的非法向量数（零向量/NaN，暗坑 K35）。
	RejectedChunks int `json:"rejected_chunks,omitempty"`

	// 构建期 embedding 进度（Stage 4 D8，加性 omitempty，暗坑 K53）：
	// PendingChunks 是本次构建仍待嵌入的唯一内容数，EmbeddedChunks 是
	// 已完成数；构建结束后归零。JournalEntries 是断点续嵌暂存区中
	// 已付费未发布的向量条数（D4）。
	PendingChunks  int `json:"pending_chunks,omitempty"`
	EmbeddedChunks int `json:"embedded_chunks,omitempty"`
	JournalEntries int `json:"journal_entries,omitempty"`
	// JournalRepair 说明本进程打开该工作区 journal 时对文件做过的修复：跳过文件
	// 中间读不通过的数据（对应内容重新送审）、截掉末尾不完整的记录、删除改写中途
	// 残留的临时文件（暗坑 K40 改规则，加性 omitempty）。进程重启后不保留，日志里
	// 有同样的一行。
	JournalRepair string `json:"journal_repair,omitempty"`
	// EmbedRatePerMin/EmbedETASeconds 是构建期嵌入速率与剩余时间估算
	// (灰度反馈 2026-08-07:只见 pending 无 ETA;加性 omitempty,
	// 构建结束归零)。估算按本次构建平均速率,provider 限速波动下仅供
	// 参考。
	EmbedRatePerMin int `json:"embed_rate_per_min,omitempty"`
	EmbedETASeconds int `json:"embed_eta_seconds,omitempty"`
	// BulkJob 是离线批车道在途作业标签(T8,加性 omitempty):形如
	// "voyage:<job-id> in_progress 1200/5000"。服务端 12h 完成窗内构建
	// 保持 in_flight,调用方经此判断"在排队"而非"卡死"。
	BulkJob string `json:"bulk_job,omitempty"`

	// ProviderState 是 embedding circuit 状态：healthy/backoff/candidate；
	// backoff 时 BackoffUntil 指明恢复探测时间（§15）。
	ProviderState string     `json:"provider_state,omitempty"`
	BackoffUntil  *time.Time `json:"backoff_until,omitempty"`
	// LastError 是最近一次 provider 失败的脱敏消息。
	LastError string `json:"last_error,omitempty"`
	// QueryProviderState 展示查询嵌入自己的健康状态。索引失败不会改变
	// 查询熔断器，因此不能用 ProviderState 代替此字段判断查询是否可用。
	QueryProviderState string `json:"query_provider_state,omitempty"`
	// Governor* 展示当前索引窗口、在途请求、速率暂停及资源等待原因。
	// 不再提供固定最大窗口；没有对应状态的可选字段省略。
	GovernorRateLearning   bool       `json:"governor_rate_learning,omitempty"`
	GovernorTargetTPM      int        `json:"governor_target_tpm,omitempty"`
	GovernorWindow         int        `json:"governor_window,omitempty"`
	GovernorResourceReason string     `json:"governor_resource_reason,omitempty"`
	GovernorAdjustment     string     `json:"governor_adjustment,omitempty"`
	GovernorInFlight       int        `json:"governor_in_flight,omitempty"`
	GovernorPausedUntil    *time.Time `json:"governor_paused_until,omitempty"`
	// GovernorLatencyP50Ms 是最近至多 64 个成功的索引嵌入请求的耗时中位数
	// （毫秒，进程内全部工作区共享）。
	GovernorLatencyP50Ms int `json:"governor_latency_p50_ms,omitempty"`
	// LastEmbed* 是该工作区最近一次发出嵌入请求的构建在嵌入阶段的请求尝试数
	// （含重试）、其中收到 429 的次数与因限速等待的秒数。构建慢时据此区分
	// 请求多、被限速还是单个请求慢。计数取自进程内共享的吞吐治理器，几个
	// 工作区同时构建时包含彼此的请求。
	LastEmbedRequests        int `json:"last_embed_requests,omitempty"`
	LastEmbedRateLimited     int `json:"last_embed_rate_limited,omitempty"`
	LastEmbedRateWaitSeconds int `json:"last_embed_rate_wait_seconds,omitempty"`
	// SharedReused 是该工作区最近一次构建从共享向量库复用的唯一键数；
	// SharedVectorsBytes 是当前 embedding 身份的共享向量库在磁盘上的字节数
	// （不自动删除，用户可整目录删除，已发布的索引不受影响）；
	// SharedVectorsError 是最近一次构建读写共享库的错误，读写失败只影响复用，
	// 缺口照常送审。
	SharedReused       int    `json:"shared_reused,omitempty"`
	SharedVectorsBytes int64  `json:"shared_vectors_bytes,omitempty"`
	SharedVectorsError string `json:"shared_vectors_error,omitempty"`
	// Usage 是本进程启动以来该工作区成功送审、服务商在响应里报告的用量：
	// 构建期文档嵌入，以及检索期查询嵌入与精排。进程重启后归零，计费以
	// 服务商账单为准。LastEmbedTokens 是最近一次发出文档嵌入请求的构建
	// 报告的 tokens。
	Usage           *UsageCounts `json:"usage,omitempty"`
	LastEmbedTokens int64        `json:"last_embed_tokens,omitempty"`

	// Rerank* 描述精排 provider（未配置时 RerankDisabledReason 解释原因）。
	RerankProvider       string `json:"rerank_provider,omitempty"`
	RerankState          string `json:"rerank_state,omitempty"`
	RerankDisabledReason string `json:"rerank_disabled_reason,omitempty"`
	// RerankCalls、RerankRetries、RerankSlowestAttemptMs 是本进程启动以来该
	// 工作区检索发出的精排调用次数、其中的重试次数与最长单次尝试耗时。
	RerankCalls            int64 `json:"rerank_calls,omitempty"`
	RerankRetries          int64 `json:"rerank_retries,omitempty"`
	RerankSlowestAttemptMs int64 `json:"rerank_slowest_attempt_ms,omitempty"`
}

// MultiRetrievalStatus 汇总一次跨工作区检索的每仓结果。
type MultiRetrievalStatus struct {
	ProviderProfileID string `json:"provider_profile_id,omitempty"`
	TotalWorkspaces   int    `json:"total_workspaces"`
	SuccessCount      int    `json:"success_count"`
	FailureCount      int    `json:"failure_count"`
	// DegradedCount 是成功但处于降级的工作区数（P2，review 二批；
	// omitempty 加性，wire 不变）。降级仓计入 SuccessCount 而非
	// FailureCount——结果可用，但质量受限须外显。
	DegradedCount  int                    `json:"degraded_count,omitempty"`
	PartialFailure bool                   `json:"partial_failure"`
	Workspaces     []MultiWorkspaceStatus `json:"workspaces"`
}

// DegradedBanner 返回跨仓降级聚合横幅（无降级仓时为空串）。放在聚合
// 文本首行，与单仓 [DEGRADED] 首行横幅同一心智模型（决策 11）；文本被
// 截断时每仓状态仍可经 multi_status 结构化字段获取（P3 兜底）。
func (s MultiRetrievalStatus) DegradedBanner() string {
	if s.DegradedCount == 0 {
		return ""
	}
	return fmt.Sprintf("[DEGRADED] %d of %d workspaces returned degraded results; see per-workspace banners and multi_status\n", s.DegradedCount, s.TotalWorkspaces)
}

// MultiWorkspaceStatus 是跨工作区检索中单个工作区的结果条目。
type MultiWorkspaceStatus struct {
	DirectoryPath string `json:"directory_path"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`

	// —— 每仓降级透明性字段（P2，review 二批：此前两条聚合路径都把
	// Result 的降级字段剥离，multi_status 里降级仓与健康仓同形——
	// "禁止静默降级"在 multi 工具面的缺口）。语义同 Result 的同名
	// 字段；全部 omitempty，错误仓与纯词法零配置路径不出现，wire 加性。
	RetrievalMode    string          `json:"retrieval_mode,omitempty"`
	DegradedReason   string          `json:"degraded_reason,omitempty"`
	SemanticCoverage string          `json:"semantic_coverage,omitempty"`
	IndexFreshness   *IndexFreshness `json:"index_freshness,omitempty"`
}

// WorkspaceStatus 描述单个工作区的索引与运行状态。
//
// 字段与 JSON 形状迁移自 workspace.WorkspaceStatus；IndexRevision/Engine
// 为通用引擎字段，legacy ACE 路径不填充。
type WorkspaceStatus struct {
	DirectoryPath          string                `json:"directory_path"`
	PathKind               string                `json:"path_kind,omitempty"`
	HostOS                 string                `json:"host_os,omitempty"`
	ServedBy               *runtimeinfo.ServedBy `json:"served_by,omitempty"`
	ProviderProfileID      string                `json:"provider_profile_id,omitempty"`
	ProviderState          string                `json:"provider_state,omitempty"`
	CheckpointID           string                `json:"checkpoint_id,omitempty"`
	IndexRevision          string                `json:"index_revision,omitempty"`
	Engine                 string                `json:"engine,omitempty"`
	Semantic               *SemanticStatus       `json:"semantic,omitempty"`
	FileCount              int                   `json:"file_count"`
	InFlight               bool                  `json:"in_flight"`
	Stage                  IndexStage            `json:"stage"`
	LastSyncReason         SyncReason            `json:"last_sync_reason,omitempty"`
	LastErrorStage         IndexStage            `json:"last_error_stage,omitempty"`
	LastUploaded           int                   `json:"last_uploaded,omitempty"`
	LastAdded              int                   `json:"last_added,omitempty"`
	LastDeleted            int                   `json:"last_deleted,omitempty"`
	WatchEnabled           bool                  `json:"watch_enabled,omitempty"`
	WatchScheduled         bool                  `json:"watch_scheduled,omitempty"`
	WatchRunning           bool                  `json:"watch_running,omitempty"`
	LastError              string                `json:"last_error,omitempty"`
	WatchError             string                `json:"watch_error,omitempty"`
	UpstreamStatus         string                `json:"upstream_status,omitempty"`
	UpstreamLastStatusCode int                   `json:"upstream_last_status_code,omitempty"`
	UpstreamRetryAfter     string                `json:"upstream_retry_after,omitempty"`
	UpstreamBackoffUntil   *time.Time            `json:"upstream_backoff_until,omitempty"`
	UpstreamLastError      string                `json:"upstream_last_error,omitempty"`
	UpstreamLastFailure    *time.Time            `json:"upstream_last_failure,omitempty"`
	UpstreamLastSuccess    *time.Time            `json:"upstream_last_success,omitempty"`
	LastStartedAt          *time.Time            `json:"last_started_at,omitempty"`
	LastFinishedAt         *time.Time            `json:"last_finished_at,omitempty"`
	StageStartedAt         *time.Time            `json:"stage_started_at,omitempty"`
	LastWatchAt            *time.Time            `json:"last_watch_at,omitempty"`
	NextWatchAt            *time.Time            `json:"next_watch_at,omitempty"`
	LastBackgroundSyncAt   *time.Time            `json:"last_background_sync_at,omitempty"`
	UpdatedAt              *time.Time            `json:"updated_at,omitempty"`
	// TopLevelFileCounts 是现役索引按顶层目录的文件计数(灰度反馈三
	// C.1:文件选择遵循 ignore 链但排除面完全黑盒,使用方为定位
	// docs/ 缺失做了一整轮对照实验)。根文件归 "."。加性 omitempty。
	TopLevelFileCounts map[string]int `json:"top_level_file_counts,omitempty"`
	// StatSnapshot 说明本进程对该工作区 stat 快照(索引子树目录下的 stat-snapshot.json,
	// 让重启后的第一次扫描跳过未变文件的重新哈希)的处理:已加载多少条、丢弃多少条、
	// 整份作废的原因、文件不存在,以及最近一次保存。加性 omitempty。
	StatSnapshot string `json:"stat_snapshot,omitempty"`
	// HeavyBuild 在在建构建按估算峰值内存属于重型构建时出现：排队等名额（queued）
	// 或已取得名额（running）。加性 omitempty。
	HeavyBuild *HeavyBuildStatus `json:"heavy_build,omitempty"`
}

// HeavyBuildStatus 说明一次重型构建的排队情况。同一用户在本机的全部 openACE 进程共享
// OPENACE_HEAVY_BUILD_SLOTS 个名额（默认 1），名额被占时重型构建在扫描之后、切分之前
// 等待；有可服务 revision 的工作区，检索不为它等待，先用已有索引作答。
type HeavyBuildStatus struct {
	// State 为 queued（等名额）或 running（已取得名额，或名额不可用、没有排队）；
	// Since 是进入该状态的时刻。
	State string     `json:"state"`
	Since *time.Time `json:"since,omitempty"`
	// BuildMode 是 full 或 delta；EstimatedPeakMiB 是构建前按内容字节估算的匿名内存峰值。
	BuildMode        string `json:"build_mode"`
	EstimatedPeakMiB int64  `json:"estimated_peak_mib"`
	// Slots 是名额数；Holders 是当前持有名额的进程号与它们写下的说明（工作区、构建
	// 形态、估算峰值、开始时刻）。
	Slots   int      `json:"slots"`
	Holders []string `json:"holders,omitempty"`
	// Error 是名额目录不可用时没有排队、直接构建的原因。
	Error string `json:"error,omitempty"`
}

// UsageCounts 是成功送审后服务商在响应里报告的用量：文档嵌入、查询嵌入与
// 精排的 tokens 与请求数分列，服务商按这个数计费。成功响应里没有用量字段
// （部分自部署服务）时只计入 UnreportedRequests，不估算。
//
// *_abandoned_requests 与 *_abandoned_bytes 是单次尝试到了超时、调用方仍在
// 等待而被放弃的请求数与请求体字节数。这些请求已经发出，服务商可能照常处理
// 并计费，openACE 随后重发同一批内容；服务商没有返回用量，只记字节数，不估
// tokens。为 0 时不输出。
type UsageCounts struct {
	DocumentTokens     int64 `json:"document_tokens,omitempty"`
	DocumentRequests   int64 `json:"document_requests,omitempty"`
	QueryTokens        int64 `json:"query_tokens,omitempty"`
	QueryRequests      int64 `json:"query_requests,omitempty"`
	RerankTokens       int64 `json:"rerank_tokens,omitempty"`
	RerankRequests     int64 `json:"rerank_requests,omitempty"`
	UnreportedRequests int64 `json:"unreported_requests,omitempty"`

	DocumentAbandonedRequests int64 `json:"document_abandoned_requests,omitempty"`
	DocumentAbandonedBytes    int64 `json:"document_abandoned_bytes,omitempty"`
	QueryAbandonedRequests    int64 `json:"query_abandoned_requests,omitempty"`
	QueryAbandonedBytes       int64 `json:"query_abandoned_bytes,omitempty"`
	RerankAbandonedRequests   int64 `json:"rerank_abandoned_requests,omitempty"`
	RerankAbandonedBytes      int64 `json:"rerank_abandoned_bytes,omitempty"`
}

// IsZero 报告是否没有任何送审记录。
func (u UsageCounts) IsZero() bool {
	return u == UsageCounts{}
}

// IndexGCReport 是索引子树回收（POST /v1/index/gc 与 openace-mcp daemon gc）的
// 结果：缓存里每个工作区索引子树的源目录、大小与判定。DryRun 为真时只列出、
// 不删除。TTL 是配置的宽限期（OPENACE_ORPHAN_INDEX_TTL），off 表示不自动删除，
// 此时手动回收按默认宽限期 24 小时判定。
type IndexGCReport struct {
	DryRun       bool           `json:"dry_run"`
	TTL          string         `json:"ttl"`
	Subtrees     []IndexSubtree `json:"subtrees"`
	DeletedBytes int64          `json:"deleted_bytes,omitempty"`
}

// IndexSubtree 是一个工作区索引子树的回收判定。Bytes 是子树内文件大小之和；
// ReclaimableBytes 只计链接数为 1 的文件（硬链接到别处的文件删除后不释放空间）。
// Status 取值：active（本 daemon 正在服务）、present（源目录存在）、
// orphan-pending（源目录不在，未过宽限期）、orphan（可回收，dry-run 时只列出）、
// deleted（已删除）、unknown-source（读不到源目录，不回收）、parent-missing
// （源目录的上一级也不在，可能是未挂载的盘，不回收）、locked（有存活进程持有
// 写锁，跳过）、delete-failed（删除出错，见 Detail）。
type IndexSubtree struct {
	Key              string    `json:"key"`
	Source           string    `json:"source,omitempty"`
	Bytes            int64     `json:"bytes"`
	ReclaimableBytes int64     `json:"reclaimable_bytes"`
	LastModified     time.Time `json:"last_modified"`
	Status           string    `json:"status"`
	Detail           string    `json:"detail,omitempty"`
}

// ProviderHealth 是 daemon_status 的 provider_health：各条模型服务调用路径的
// 熔断器状态与最近一次失败，全部工作区共用。provider 持续拒绝请求（例如账户
// 被停用）时，只看 daemon_status 就能发现，不必等检索报错。没有配置的路径为空。
type ProviderHealth struct {
	// Embedding 是索引嵌入（构建与补嵌）路径。
	Embedding *ProviderPathHealth `json:"embedding,omitempty"`
	// Query 是查询嵌入路径，与索引嵌入各自退避。
	Query *ProviderPathHealth `json:"query,omitempty"`
	// Rerank 是精排路径。
	Rerank *ProviderPathHealth `json:"rerank,omitempty"`
}

// ProviderPathHealth 是一条调用路径的健康状态。State 为 healthy、backoff 或
// candidate（退避结束、等待下一次请求验证）；LastError 与 LastFailureAt 在恢复
// 后仍保留最近一次失败，配合 LastSuccessAt 判断是否已恢复。KeySuffix 是该路径
// 所用 key 的末四位（key 短于 12 个字符时为空），用来核对 daemon 实际用的是
// 哪把 key：key 不进配置指纹，daemon 带的是拉起它的会话的环境。
type ProviderPathHealth struct {
	State               string     `json:"state"`
	BackoffUntil        *time.Time `json:"backoff_until,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	LastFailureAt       *time.Time `json:"last_failure_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	KeySuffix           string     `json:"key_suffix,omitempty"`
}

// ProviderUsage 是本进程启动以来向模型服务商成功送审的用量累计（全部工作区
// 合计），进入 daemon_status 的 provider_usage。
type ProviderUsage struct {
	Since          time.Time `json:"since"`
	EmbeddingModel string    `json:"embedding_model,omitempty"`
	RerankModel    string    `json:"rerank_model,omitempty"`
	UsageCounts
}
