# openACE MCP

`openACE` 是 **Open Agent Context Engine**——纯 Go、单二进制、无 CGO、无 sidecar 的本地代码检索引擎,经 MCP 工具接入 AI IDE / agent。

- **检索内核自有**:AST 声明级切分(十三语言内嵌 Tree-sitter,纯 Go 运行时)、BM25 词法索引、本地向量索引、加权 RRF 融合、可选精排编排、immutable 增量索引、显式降级。
- **模型自备**:embedding/rerank 模型不自研也不默认推介任何厂商——由你自备模型服务经可替换 provider 接入(OpenAI-compatible 自部署/托管端点,或 voyage/tei 形状端点)。
- **两条硬承诺**:不配置任何模型服务时,**词法检索零凭据完整可用**;任何语义链路故障都**显式标记,绝不静默降级**。

AI agent 复用本机索引与常驻 daemon 检索本地仓库,而不是为每个会话、每个 subagent 反复启动重型进程、重复扫描 workspace。

## 快速开始(推荐:先装二进制,再贴配置)

### 第 1 步:安装

需要 Go `>= 1.23`。

Linux / macOS / WSL:

```bash
go install -tags "grammar_subset,grammar_subset_python,grammar_subset_typescript,grammar_subset_tsx,grammar_subset_javascript,grammar_subset_java,grammar_subset_rust,grammar_subset_c,grammar_subset_cpp,grammar_subset_c_sharp,grammar_subset_kotlin,grammar_subset_ruby,grammar_subset_php" \
  github.com/AoManoh/openace-mcp/cmd/openace-mcp@latest
```

Windows PowerShell:

```powershell
go install -tags "grammar_subset,grammar_subset_python,grammar_subset_typescript,grammar_subset_tsx,grammar_subset_javascript,grammar_subset_java,grammar_subset_rust,grammar_subset_c,grammar_subset_cpp,grammar_subset_c_sharp,grammar_subset_kotlin,grammar_subset_ruby,grammar_subset_php" github.com/AoManoh/openace-mcp/cmd/openace-mcp@latest
```

网络受限时在命令前加 `GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.google.cn`(PowerShell 用 `$env:GOPROXY=...` 形式)。

> `-tags` 选择内嵌的 Tree-sitter 语法子集(当前 AST 支持的十三种语言,二进制约 30MB)。省略 `-tags` 功能完全一致,但内嵌全部 206 种语法(约 49MB)——切分行为不变,只是体积更大。

#### 选版本:`@latest`、`@main` 还是 `@<commit>`

三种写法装出来的二进制用法完全相同,区别只在"拿到哪一份代码"和"什么时候会变":

| 写法 | 解析到 | 版本号形态(`openace-mcp version` / `daemon_status`) | 什么时候变化 | 适合 |
|---|---|---|---|---|
| `@latest` | 最新正式发布 tag(GitHub Releases 有对应发布说明) | `v0.5.0` | 只在打出新 tag 时 | 日常使用;想知道"这版改了什么"时看发布说明 |
| `@main` | 主分支最新提交,含尚未发布的修复与变更 | `<基础版本>-0.<UTC提交时间>-<12位提交hash>` | 每次重跑安装都可能变 | 跟进最新修复、参与灰度反馈 |
| `@<commit>` | 指定提交 | 同上形态,时间与 hash 为该提交 | 从不 | 复现问题、锁定构建 |

`@main` 经 Go module proxy(尤其镜像代理)可能解析到代理缓存的稍旧提交而非远端最新,装完用 `openace-mcp version` 核对。升级就一步:重跑同一条安装命令。Unix 上旧 daemon 会被下一个新会话自动接管,开着的 IDE 会话也会在下次调用时自己跟上;Windows 需要手动收尾——停掉旧的 `openace-mcp daemon` 进程,再重启 MCP 会话。

### 第 2 步:把配置贴进你的 MCP 客户端

二进制默认装到 `$(go env GOPATH)/bin`(通常 `~/go/bin/openace-mcp`,Windows 为 `%USERPROFILE%\go\bin\openace-mcp.exe`)。**客户端找不到命令时,把 `command` 写成上述绝对路径**(IDE 启动子进程通常不经过 shell,`$HOME`/`%USERPROFILE%` 不会展开)。

**Claude Desktop**(`claude_desktop_config.json`,macOS: `~/Library/Application Support/Claude/`,Windows: `%APPDATA%\Claude\`):

```json
{
  "mcpServers": {
    "openace": {
      "command": "openace-mcp",
      "env": {
        "OPENACE_MODE": "auto"
      }
    }
  }
}
```

**Cursor**(项目内 `.cursor/mcp.json` 或全局 `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "openace": {
      "command": "openace-mcp",
      "env": {
        "OPENACE_MODE": "auto"
      }
    }
  }
}
```

**其他支持 MCP stdio 的客户端**(Windsurf/Cline/Codex 等):同上形状——`command` 指向 `openace-mcp`,按需加 `env`。

到这里就可用了:让 AI 调 `codebase_retrieval` 工具、传入你的项目目录,即得纯词法检索(零凭据、零出网)。要开语义混合检索,继续看下一节。

### 启动方式:预装二进制,还是每次启动时解析(`go run`)

MCP 客户端每次启动 agent 会话都会重新拉起 `command` 指定的进程。`command` 写成预装的二进制,还是写成 `go run …@latest` / `go run …@main`,决定了每一次启动时发生什么:

| `command` 写法 | 每次启动 MCP 时发生什么 | 版本什么时候变 | 代价 |
|---|---|---|---|
| `openace-mcp`(预装二进制,上文第 1 步) | 直接执行本机二进制,不访问网络 | 只在你重跑 `go install` 时 | 无;升级需要你主动执行一次安装命令 |
| `go run …@latest` | 先向 Go module proxy 查询当前最新 tag(本机实测 0.65 秒,该版本已编译过时),有新 tag 后的第一次启动现场下载并编译(本机实测 13–38 秒) | 每次有新正式发布,下一次启动自动换上 | 每次启动都需要网络与 Go 工具链;新版本首次启动慢,可能撞上客户端的 MCP 启动超时 |
| `go run …@main` | 同上,但查询的是主分支最新提交;主分支每前进一次,下一次启动就重新编译 | 每次主分支有新提交 | 同上且更频繁;会拿到尚未发布的变更 |

`go run` 形态的配置(把 `@latest` 换成 `@main` 即跟主分支):

```json
{
  "mcpServers": {
    "openace": {
      "command": "go",
      "args": ["run", "github.com/AoManoh/openace-mcp/cmd/openace-mcp@latest"],
      "env": {
        "GOPROXY": "https://goproxy.cn,direct",
        "GOSUMDB": "sum.golang.google.cn",
        "OPENACE_MODE": "auto"
      }
    }
  }
}
```

两点须知:`args` 里不加 `-tags` 时编译的是全语法体积(约 49MB),加上第 1 步那串 `-tags` 参数可缩小体积、缩短编译;`go run` 模式下会话中途的版本跟随不生效——新版本只在下一次启动 MCP 时换上,连接时对旧 daemon 的自动接管照常工作。日常使用推荐预装二进制;Windows 下客户端找不到 `go` 时,把 `command` 写成 `go.exe` 绝对路径。

## 开启语义混合检索(模型自备)

openACE 不绑定任何模型服务商:你只需要回答"向哪个地址、调用哪个模型",每个阶段各写三项——地址、模型 id、key(自部署可空)。请求形状(OpenAI 兼容 / Voyage / TEI)按地址自动识别,服务商差异全部收在 openACE 内部的 adapter 里;向量维度启动后自动探测一次并缓存,也可以显式写。

```jsonc
// 片段:并入上文 MCP 配置的 "env" 对象
"env": {
  "OPENACE_MODE": "auto",
  "OPENACE_EMBEDDING_BASE_URL": "http://127.0.0.1:8080/v1",
  "OPENACE_EMBEDDING_MODEL": "<your-embedding-model>",
  "OPENACE_EMBEDDING_API_KEY": "<key-if-required>",
  "OPENACE_RERANK_BASE_URL": "https://api.voyageai.com/v1",
  "OPENACE_RERANK_MODEL": "rerank-3",
  "OPENACE_RERANK_API_KEY": "<your-rerank-key>"
}
```

规则只有三条,对 embedding 与 rerank 各自独立成立:

1. 地址和模型 id 都写了 = 启用;都没写 = 该阶段关闭(embedding 关闭是纯词法检索,rerank 关闭是按融合序返回),状态里如实显示"未配置",不算错误;只写了一项、或只写了 key = 启动报配置错误,错误里指明缺哪项并给示例。
2. 没有跨阶段的共享 key 或共享地址:两个阶段用同一家服务时,地址写两遍。这样"网关没有 rerank"这类问题在启动期就按阶段暴露,而不是第一次查询时才发现。
3. 形状识别不了或想强制时,才写可选的 `OPENACE_EMBEDDING_ADAPTER`(`openai` / `voyage` / `off`)或 `OPENACE_RERANK_ADAPTER`(`standard` / `tei` / `off`);自部署 TEI 的 rerank 端点没有固定主机名,需要显式 `tei`。

**从 v0.5.x 升级(v0.6.0 起的破坏性变更)**:`VOYAGE_API_KEY`、`OPENACE_EMBEDDING_PROVIDER`、`OPENACE_RERANK_PROVIDER` 不再被读取,设置了会在启动时得到带迁移写法的错误;`OPENACE_EMBEDDING_BATCH_API` 的取值改为 `on`/`off`。原来只配 key 的用户请补上 `OPENACE_EMBEDDING_BASE_URL=https://api.voyageai.com/v1`、`OPENACE_EMBEDDING_MODEL=voyage-code-3`、`OPENACE_RERANK_BASE_URL=https://api.voyageai.com/v1`、`OPENACE_RERANK_MODEL=rerank-3`,并把 key 分别写到 `OPENACE_EMBEDDING_API_KEY` 与 `OPENACE_RERANK_API_KEY`。地址与模型不变时索引身份不变,不会重新嵌入。

**从 v0.6.0 及更早版本升级(词法评分改为 BM25)**

这些版本建出的词法索引没有写评分模型,实际按 Bleve 默认的 TF-IDF 打分。升级后第一次同步会在同一 cache 目录下新建一棵带 `+lex-bm25` 标记的平行索引子树,在本地重新切分、重建 BM25 词法索引,这一步不调用模型服务。重建期间这个工作区按冷仓首次检索处理,查询最多等 `OPENACE_QUERY_BUILD_WAIT` 后返回带进度的提示。旧子树原样保留,换回旧版本还能接着用;确认不再回退后可以手动删除。

embedding 地址、模型、维度和内置嵌入模板都没变时,新子树只读使用旧子树里已经付过费的数据,不改动旧文件:

- 迁移的全量构建按内容复用旧子树 revision 里的向量;之后经增量更新加回的内容不再查旧 revision,会重新送审。
- 每次准备送审前,先查旧子树 journal 里已付费、还没发布的向量,有就直接复用;增量更新加回的内容也会查。
- 旧子树记下的零向量内容不再送审。

以下情况新子树不为任何缺口送审,语义部分暂停:

- 旧子树的目录、journal 或批作业状态读不出来,或 journal 里有不完整、校验失败的记录。
- 待送审的内容登记在旧子树尚未回收结果的 Batch 作业里(开着 `OPENACE_EMBEDDING_BATCH_API` 时在批作业中途升级),或旧子树有一条未收尾的提交意向。
- 旧子树登记的某个 Batch 作业没有可用的输入键清单(`keys` 缺失、为空,或有一项不是 64 位小写十六进制),无法确定它覆盖哪些内容。

暂停期间已复用的向量照常参与检索,结果照常返回,同步结果和检索横幅带 `semantic-migration-blocked`,`workspace_status` 的 `semantic.last_error` 写明涉及的文件、实际错误和恢复办法。一个向量也没能复用、新索引里没有任何向量时,同步和检索返回错误,不以纯词法结果作答。设了 `OPENACE_QUALITY_STRICT=on` 时,只要暂停就直接返回错误。

暂停原因随当前索引版本一起保存,进程重启后不用等同步就能看到。增量构建只检查本次变更,其他文件的暂停原因会继续保留;全量构建重新检查后确认原因已解除,或语义覆盖补齐时,新发布的版本清除该原因。

恢复办法:通常是用升级前的版本对该工作区同步一次,让它回收作业或处理损坏的 journal;也可以在确认这些旧数据不再需要后手动移走对应文件,这时缺口会重新送审计费。

配置指纹也加入了词法评分模型,新 wrapper 不会复用仍按 TF-IDF 打分的旧 daemon。

接入后查询自动升级:BM25 与向量各召回前 60 段,按 RRF K=20、词法权重 0.15、向量权重 0.85 融合,前 50 段送精排。精排默认启用。在 12 个真实仓、720 条查询的评测里,精排把核心召回率比纯融合抬高了 12.8 个百分点;那次评测的词法路实际按 TF-IDF 打分,该组评测尚未在 BM25 下重新执行。rerank 端点默认按通用 rerank 形状接入(覆盖 Voyage、Cohere、Jina 与多数网关),自部署 TEI 需要显式 `OPENACE_RERANK_ADAPTER=tei`。配置了 embedding 而没配 rerank 时,结果会带一条 `rerank-unconfigured` 提示;补上 `OPENACE_RERANK_BASE_URL` 与 `OPENACE_RERANK_MODEL`(服务需要时再加 `OPENACE_RERANK_API_KEY`),或者显式设 `OPENACE_RERANK_ADAPTER=off` 确认放弃,提示就消失。当前生产验证组合是 `voyage-code-3` + `rerank-3`;代码不内置默认模型,模型 id 需要显式写。召回质量最终取决于你选的模型,挑面向代码检索、口碑可靠的。

### 行为与边界(如实声明)

- **不配模型服务也能用**:没有配置 embedding 时 BM25 检索零凭据、零出网完整工作,不出现降级标记。
- **配置了 embedding 就只用语义检索的结果作答**:查询嵌入失败(模型服务不可达、超时、响应无效)、索引里还没有任何向量(首次建索引期间)、向量文件损坏时,检索返回写明原因的错误,不返回纯词法结果;查询嵌入失败时错误里带熔断状态和下次允许请求的时刻,没有向量时带构建进度,向量文件损坏时已登记修复、下次同步重建。原因:同一组 12 个仓库的评测里,纯词法的核心召回率是 0.18,混合检索加精排是 0.80;只拿词法结果,调用方容易把没找到当成不存在,而精确关键词搜索用调用方自己的 grep 更完整。
- **词法评分与已知限制**:词法路用 Bleve v2.5.7 自带的 BM25(k1=1.2、b=0.75,未调参)。评分模型写在每个索引段里,打开时逐段核对,评分模型不符的段按损坏处理,不会和 BM25 段混在一起排序。增量更新会让一个索引版本暂时由多个段组成,文档数、含词文档数和平均字段长度按段各自统计,跨段的词法分数并不严格可比;合并(compaction)会改变这些统计,排名也可能随之变化。Bleve 的平均字段长度取"字段词典基数 ÷ 文档数"向上取整,不是平均词数。各词法子句的权重是在实际 TF-IDF 打分下调出来的,改用 BM25 后沿用原值,没有重新调参。
- **其余缺口显式标出,由你支配**:语义覆盖不完整(部分片段缺向量)、索引不是最新(`stale-index`、`index-building`、`index-refreshing`)、语义迁移暂停或精排失败时,照常返回结果,首行出现 `[DEGRADED] <原因>; mode=...; semantic_coverage=...` 横幅,结构化字段同步携带 `retrieval_mode`/`degraded_reason`/`semantic_coverage`。`OPENACE_RERANK_DEGRADE=deny` 拒绝精排调用失败、无效响应和 token 预算连一条候选都装不下的情况;预算只容纳部分候选时,至少一条有效精排即算生效。配置了 embedding 而没有配置精排时只给 `rerank-unconfigured` 提示。`OPENACE_QUALITY_STRICT=on` 拒绝以上任何缺口;显式 `OPENACE_RERANK_ADAPTER=off` 不算缺口。能从索引提前判定的缺口(没有向量、覆盖不足、迁移暂停)在发出查询嵌入之前就判定。拒绝只影响这次响应,错误写明原因与对应环境变量,已发布的索引和已付费的向量不受影响。不存在静默降级。
- **覆盖缺口列到文件**:部分片段缺向量时,结果开头的 `[COVERAGE]` 行和结构化字段 `uncovered_files` 列出这些文件,语义检索没有覆盖它们,需要时自己查;缺向量的文件超过 50 个时只列前 50 个,`uncovered_files_total` 给出总数,`[COVERAGE]` 行另写其余文件所在的目录,照常作答;覆盖率低于 50% 时结果会主要来自词法匹配,检索返回 `semantic-coverage-low` 错误并写明缺口所在;需要有缺口就报错时设 `OPENACE_QUALITY_STRICT=on`。模型服务永久拒绝的片段(返回零向量或无效值)不再送审,也不计入 `semantic_coverage` 的分母,所在文件在 `[COVERAGE]` 行与 `provider_rejected_files` 中单独列出(最多 50 个),这些片段只能经词法部分命中。
- **用旧索引作答时列出改动过的文件**:结果标 `stale-index`、`index-building` 或 `index-refreshing` 时,`[DEGRADED]` 横幅下一行是 `[INDEX]`。这一行写明作答所用索引的 revision 和发布时间,以及最近一次扫描看到的、此后磁盘上新增、修改或删除的文件,例如 `[INDEX] snapshot=rev-… published=2026-11-05T01:02:03Z scanned=2026-11-05T01:07:03Z pending=2: main.go, old.md (deleted)`。文件按路径最多列 50 个,其余只给总数;扫描还没完成或失败时写 `pending=unknown`。结构化字段 `index_freshness` 携带同样的内容。这些文件的检索结果可能是旧内容,需要时直接读磁盘上的文件。
- **成本边界**:embedding/rerank 的调用与计费发生在你自己的模型服务上。索引期按变更内容付费——未变更 chunk 跨 revision 复用向量,不重复付费;查询期每次消耗一次 query embedding(启用 rerank 时另加一次精排调用)。预算护栏建议设在你的服务/账户侧。大额首建(万级 chunk 以上)可开 `OPENACE_EMBEDDING_BATCH_API=on` 走批作业:同样的向量,费用少三分之一,代价是服务端排队(上限 12 小时,实测通常快得多);首建排队期间还没有向量,检索返回带进度的错误,已有索引的工作区照常用当前索引作答;daemon 重启会接着等同一个作业,不会重复交钱。
- **数据边界**:索引在本机 cache 目录保存被索引文件的明文片段副本(权限仅当前用户);启用 embedding 时 chunk 内容会发送到你配置的模型服务。使用任何**托管**服务前请自行核实其数据保留与训练条款(多数托管服务默认可将数据用于训练,需显式退出);自部署端点无此顾虑。`.openaceignore` 与内置敏感文件 denylist 先于一切生效。
- **向量身份隔离**:模型/维度/端点、内置嵌入模板版本或切分器版本(如新增 AST 语言批次)任一变化,创建平行索引子树并全量重建(一次 corpus 全量嵌入费用,旧子树保留可回退);换 key 不触发重建。
- **增量索引**:首建后编辑只重建变更文件,删除/重命名立即从结果消失;旧段里已删除的内容和同一片段的重复记录都不占召回名额。嵌入费用有界于变更量。delta 链自动本地合并(compaction,零模型调用);索引只保留最近两个 revision,内容按需读取不常驻内存。
- **索引不挤兑查询,限流不停摆**:交互查询与索引批各持独立熔断——大仓索引撞 429 风暴时,你正在敲的检索照常 hybrid。风暴本身由治理器消化:先按 Retry-After 降速续跑(而不是熔断停摆),速率压到地板仍被拒才全停保护费用。自部署服务没有 429,治理器改看延迟:短窗延迟明显偏离基线就收并发窗口,恢复平稳再逐步放开。
- **中断不丢付费进度**:每批嵌入成功即写本地 journal;超时/取消/进程被杀后,下次 sync 复用已付费向量只补缺口,不论这期间文件有没有变化(模型服务退避期间除外)。为补缺口重建了一次索引却一个缺口也没补上时,之后文件有变化的 sync 只处理变化的文件,不再反复整份重写,`workspace_status` 的 `last_error` 写明原因;之后某次补齐有进展,或 daemon 重启,即恢复。进度经 `workspace_status` 实时可见。
- **多个 worktree 不重复付费**:每批新嵌入的向量另记一份到 cache 目录下的 `<namespace>/shared-vectors/`,按 embedding 身份(地址、模型、维度、嵌入模板)分目录存放。同一仓库的另一个 worktree 或副本首建时,相对路径和内容都相同的片段直接复用这些向量,不再送审;复用条数见同步结果与 `workspace_status` 的 `shared_reused`,共享库大小见 `shared_vectors_bytes`。共享库不自动清理,可以随时整个删除,已建好的索引不受影响,之后新付费的向量会重新记入。
- **崩溃与多进程安全**:任意时刻杀进程,重启自动恢复、无重复付费;同一索引子树写路径跨进程互斥,持锁进程崩溃后自动接管;只读检索无锁。索引 immutable、发布原子切换,数据损坏自动回退上一 revision 并自愈。
- **重启不用重新等**:Linux 与 macOS 上,每个索引目录下有一份 `stat-snapshot.json`,记着各文件的大小、修改时间、ctime、inode 与内容哈希,构建成功后最多每 10 分钟更新一次,daemon 正常退出时再写一次。重启后第一次扫描只重新读停机期间变过的文件,第一次查询照常按当前内容作答:1.1 万个文件的仓库副本,重启后第一次检索前的扫描用了 2.3 秒。这份记录不存在、与索引对不上,或在取不到 ctime 与 inode 的 Windows 原生环境里,第一次查询直接用磁盘上已发布的索引即刻应答,结果标 `index-refreshing`,后台自动对账收敛;三万文件的真实仓实测 1.6 秒拿到结果,而不是白等一轮 43 秒的全量重扫。
- **首次语义 sync 是分钟级操作**(实测 ~2,400 chunks 在托管服务 1–5 分钟),可能超过默认 `OPENACE_TOOL_TIMEOUT=110s`;首建建议临时调大(如 `600s`),或改用 `start_sync_workspace` 异步提交。

## 语言支持

| 切分方式 | 语言 |
|---|---|
| **AST 声明级**(函数/类/方法独立成块并携带符号) | Go(标准库 parser);Python、TypeScript、TSX、JavaScript、Java、Rust、C、C++、C#、Kotlin、Ruby、PHP(内嵌 Tree-sitter,纯 Go 运行时,无 CGO) |
| 确定性行窗口 | 其余全部文本语言 |

单文件解析失败(语法错误、超时、超长单行)自动回退行窗口;`workspace_status` 如实上报每语言 `ast|fallback|mixed`、语义覆盖率与 provider 健康状态。

## MCP 工具

**默认只暴露 `codebase_retrieval` 一个工具**:多工具面会让部分 AI 客户端选错工具,且每个会话为用不到的 schema 白烧 tokens。检索会自动同步 workspace,冷仓首次检索最迟 40 秒返回带构建进度的可行动提示,通常这一个工具就够了。

需要完整工具面(异步任务、状态诊断)时,在 MCP 配置的 `env` 里加:

```json
"OPENACE_MCP_TOOLS": "all"
```

也可以给逗号分隔的自定义清单(如 `"codebase_retrieval,start_sync_workspace,task_status"`);未列出的工具不再被客户端发现,但按名调用仍会被处理。完整清单:

| 工具 | 用途 |
|------|------|
| `codebase_retrieval` | 同步当前 workspace,然后混合检索(BM25 + 可选语义/精排)——**默认唯一暴露** |
| `multi_codebase_retrieval` | 显式传入多个 workspace,分仓检索 |
| `sync_workspace` | 只同步,不检索 |
| `start_codebase_retrieval` / `start_multi_codebase_retrieval` / `start_sync_workspace` | daemon 模式下提交异步任务,适合大仓库 |
| `task_status` / `list_tasks` | 查询异步任务状态/找回最近任务 |
| `workspace_status` | workspace revision、同步阶段、语义覆盖、provider 健康摘要、本进程启动以来该工作区的送审用量(`semantic.usage`,含被放弃的请求)、顶层目录文件计数(排除面可见) |
| `daemon_status` | wrapper 与 daemon 的 build、pid、cache namespace、capability、本进程启动以来全部工作区的送审用量(`provider_usage`),以及索引嵌入、查询嵌入、精排三条调用路径的状态(`provider_health`:是否在退避、连续失败次数、最近一次失败的时刻与原文、所用 key 的末四位) |
| `repo_map` | 只读的仓库地图(按目录/文件聚合的索引概览,带预算截断与 `focus` 子树参数);冷仓返回 index_not_ready,不触发索引 |
| `cancel_task` | 取消一个排队或运行中的异步任务 |
| `list_workspaces` | 列出 daemon 已知的工作区及其状态摘要 |

小仓库直接 `codebase_retrieval`;大仓库预热或跨仓问题开完整面后用 `start_*` + `task_status`(进度携带速率与 ETA 估算)。

**同步结果字段。**`sync_workspace` 与 `start_sync_workspace` 的结果描述同步后的那个 revision:`deleted` 是这次同步前后索引文件集合中被移除的路径数(包括改为忽略或不再收录的文件;被改写的文件不算删除;没有发布新 revision 与首次构建为 0),`added_chunks` 是这次实际写入的片段数;`retrieval_mode` 说明该 revision 已建立的检索能力,没有语义或没有向量为 `lexical`,有向量为 `hybrid`,不表示执行过查询或精排;配置语义时 `semantic_coverage` 与 `degraded_reason` 取自同一 revision,连续同步同一 revision 返回相同的值。检索结果的 `retrieval_mode` 是本次实际执行的链路,纯词法也显式为 `lexical`;revision 与文件数取自本次查询实际读取的 revision。

**四个检索工具的结果没有字节预算,也没有 `max_output_length` 参数。**该参数已于 2026-09-02 从 `codebase_retrieval`、`multi_codebase_retrieval` 及两个异步检索工具移除;`repo_map` 仍保留同名的地图大小预算。默认(`detail=full`)回复的形状是:按排名前 N 个候选带源码正文,其后的每个候选一行 `## 路径:起止行 符号`,中间用一行 `-- remaining results listed as paths only; Read a file to see its content --` 隔开;精排窗口(前 50 个候选)之外的候选前另有一行 `-- results below were not reranked (fused order) --`。任何候选都不会被丢掉,AI 看标题决定是否用自己的 Read 工具展开。N 由**你**在 MCP 配置里设置,不是 AI 的调用参数:`OPENACE_FULL_RESULTS`,默认 20;AI 反馈"结果太长被客户端截断"就调小,反馈"总要多 Read 一轮"就调大;设 0 则全部只给标题行(内容与 `detail=paths` 相同,只多首行一条"以下只列路径"的分隔文字)。`detail=paths` 仍可由 AI 按需选择,只回标题行。本机实测(一次检索 79 个候选):默认 N=20 约 30 KB,N=5 约 13 KB,N=0 约 4 KB。

**按产物类型分组:`artifact_kind`(可选,`any` / `code` / `tests` / `docs`)。**调用 AI 只在使用者明确要某一类文件时设置它:精排完成后,该类型的候选保持原相对顺序排到最前,其余候选按原序跟在后面,任何候选都不丢;每条结果带 `kind` 字段,分组依据可见。省略或 `any` 就是普通排名顺序,一个字节都不变。类型按路径机械规则判定,不猜意图:目录段 `test/`、`tests/`、`spec/`、`__tests__/`、`testdata/`,或文件名含 `_test.`、`.test.`、`.spec.`、以 `test_` 开头、主干以大写 `Test`/`Tests` 结尾 → `tests`;目录段 `doc/`、`docs/`、`documentation/`,或扩展名 `.md/.mdx/.rst/.adoc/.txt`,或文件名 `README*`/`CHANGELOG*` → `docs`;其余 → `code`。已知边界:框架自身的 `testing/` 目录算代码,代码目录里的 `.md` 算文档;后缀规则区分大小写,只认大写 `Test`/`Tests` 结尾(Java、C#、PHP 的类名约定),`latest.go` 这类小写结尾的普通文件算代码。`kind` 只出现在结构化结果 `hits[]` 里,正文标题行不带它;客户端不向 AI 展示结构化字段时,AI 看不到分类结果。分组把未精排的候选提到精排候选之前时,正文不再插入"以下未经 rerank 打分"的分界行,每条结果的 `reranked` 字段仍如实给出。依据:2026-09-03 在 django 快照上的 400 条"找实现"查询,精排把测试/文档排在实现之上,前五命中率因此低 8.75 个百分点;只在输出层把代码排前即可拿回(复算 +8.25 个百分点)。

**参数校验。**`detail` 只接受 `full`(默认)与 `paths`,`artifact_kind` 只接受 `any`(默认)/`code`/`tests`/`docs`;首尾空白会去掉,大小写不折叠,空值按默认值处理。四个检索工具、daemon 的同步检索与异步任务提交用同一套规则:非法取值在接收时就拒绝——MCP 返回工具错误,daemon 返回 HTTP 400,异步工具不生成任务,也不触发同步、建索引或任何模型请求。`sync_workspace`/`start_sync_workspace` 不带这两个参数的语义,不做这项校验。

**其他两个可选参数与结构化字段。**`path_prefix`(索引内相对路径前缀,如 `internal/localengine`):在词法和向量召回时只选择该子树的候选,只在使用者明确点名子树、或上一轮检索已经确认目标在该子树时使用;不要从截断的仓库地图推断前缀。`detail`:`full`(默认)/`paths`。每条结果在结构化字段 `hits[]` 里带 `path`、`start_line`、`end_line`、`symbol`、`rank`、`shown`(恒为 true)、`reranked`(是否经过精排)、`rerank_score`(精排相关度,仅 reranked 时有值)、`source`(`lexical`/`dense`/`both`,来自哪一路召回)、`kind`(`code`/`tests`/`docs`)。超长单行按字节切成的多个片段行号相同、内容不同,各自作为一条结果列出;只有共同行的内容逐行相同的块才合并,行号相邻但没有共同行的块(包括相邻的完整声明)分别列出,因为索引不记录片段在原文件中的字节位置,相邻行号不能证明两段内容连续。这些字段只在结构化结果里,正文不含;为此正文末尾的 `diagnostics:` 行给出三个汇总数:`rerank_top`(精排最高相关度)、`rerank_ge_0.5`(相关度 ≥0.5 的候选数)与 `kinds[code= tests= docs=]`(三类候选计数)。问一个仓库里不存在的概念时,典型读数是最高分 0.49、没有一条 ≥0.5;问一个真实存在的功能时最高分 0.86、二十多条 ≥0.5——AI 可以据此判断这批结果里可能没有答案。这只是报数,不做过滤。

超长文本仍有一个限制：索引记录行号，没有记录片段在行内的字节位置。两个半行内容恰好相同时，合并可能省略原文中的重复部分；需要精确全文时，应按返回路径读取源文件。相邻声明分别展示也会增加块数，`OPENACE_FULL_RESULTS` 继续按块限制带正文的结果数量。

## 运行模式

| 模式 | 适合场景 | 说明 |
|------|----------|------|
| `auto`(默认,推荐) | 日常、大仓库、多 AI 会话 | 自动复用或托管本机 daemon,多个会话共享索引,避免重复扫描与重复嵌入付费 |
| `direct` | 小仓库 smoke test、排障 | 不启动 daemon,每个 MCP 进程自己扫描检索 |
| `manual-daemon` | 高级运维、固定服务 | 你自己管理 daemon 生命周期 |

`auto` 复用 daemon 有两道门:build 一致,provider 配置指纹一致。build 过期的旧 daemon 不挡路——Unix 上新 wrapper 连接时自动接管替换,实测 0.1 秒。配置指纹不一致则明确报错,绝不静默复用。每个 daemon 响应都带 `served_by`,多 IDE/WSL 混用时一眼看出在跟谁说话。

`auto` 模式下 daemon 被停掉后,任一会话的下一次调用都会把它重新拉起。需要暂时停用(例如停住计费的后台嵌入)时,用 `openace-mcp daemon stop [--reason 原因]`:先写停用标记,再停掉 daemon;标记存在期间各会话不再自动拉起,检索直接返回写明停用时间、原因与解除命令的错误。`openace-mcp daemon resume` 删除标记,下一次调用照常拉起。`daemon_status` 的 `launched_by` 显示 daemon 是由哪个 wrapper 进程(进程号、工作目录、时间)拉起的。

## 索引范围与安全边界

默认尊重 `.gitignore` / `.ignore`,并跳过 `.env*`、`.git-credentials`、`.netrc`、credentials、私钥、证书、keystore 等敏感文件(hard denylist,不可绕过)。已有索引中的这些文件在下一次同步后不再返回;这不代表旧缓存副本或模型服务已收到的数据被物理擦除。

项目知识资产在 Git ignore 里、但希望 AI 能检索时,用 `.openaceignore` 显式纳入(gitignore 语法,支持 `!` re-include;只影响 openACE 扫描,不改变 Git 状态):

```gitignore
!AGENTS.md
!docs/
!docs/**/
!docs/**/*.md
```

规则文件只认 `.openaceignore` 这一个名字;旧 `.augmentignore` 兼容别名已于 2026-08-10 移除。安全硬拒绝名单任何规则都覆盖不了。

## 常用环境变量

| 变量 | 说明 |
|------|------|
| `OPENACE_EMBEDDING_BASE_URL` `_MODEL` `_API_KEY` | 语义路的三项:地址、模型 id、key(自部署可空)。地址与模型都给 = 启用;都不给 = 纯词法(状态显示未配置);只给一项或只给 key = 启动报配置错误。请求形状按地址识别(`api.voyageai.com` → Voyage 形状,其余 → OpenAI 兼容形状),可用 `OPENACE_EMBEDDING_ADAPTER=openai\|voyage\|off` 覆盖。地址、模型或维度变化触发平行索引全量重建 |
| `OPENACE_EMBEDDING_DIMENSION` | 向量维度。留空 = 启动后向端点发一条最短文本探测一次并缓存(缓存文件 `embedding-dimensions.json` 在 cache 根目录);显式写则跳过探测,返回向量长度与之不符时报错。启动时探测失败(端点不可达、超时或报错)服务照常启动:检索、同步和 `repo_map` 返回 `embedding-dimension-unresolved` 错误,写明失败原因和下次探测时间,`workspace_status` 照常可用;后台继续探测,认证或额度错误每 15 分钟一次,其余从 30 秒起翻倍、最长 5 分钟,成功后自动开始建索引 |
| `OPENACE_EMBEDDING_BATCH_SIZE` `_RPM_BUDGET` `_TPM_BUDGET` | 索引调用参数，默认 128 / 不限 / 不限。显式 RPM/TPM 预算按每次请求尝试计数，文档与查询的重试也计入；预算等待与重试退避不占索引并发名额。单笔需求超过预算且当前分钟尚无用量时，允许该单笔执行，避免请求永久等待。 |
| `OPENACE_EMBEDDING_MAX_CONCURRENCY` | 已于 v0.5.0（2026-09-14）退役。启用语义 provider 时设置非空值会报错，请移除此变量。索引从有限窗口开始，按完整样本组的吞吐与过载调整，没有固定并发上限。 |
| `OPENACE_THROUGHPUT_GOVERNOR` | 接受空值或 `on`；`off` 报迁移错误，请移除。第一次收到 429 后，按近一分钟服务商已接受的 token 量的 0.7 倍限速，任意一分钟内发出的 token 不超过这个目标；同一批并发请求同时收到的多个 429 只算一次限速。一分钟内没有新的 429 且有请求在排队时，目标先回到限速前的速率，之后每分钟提高 10%。尊重 Retry-After，查询与索引各持独立熔断器。`workspace_status` 的 `last_embed_requests`、`last_embed_rate_limited`、`last_embed_rate_wait_seconds` 是最近一次嵌入阶段的请求数、429 次数和限速等待秒数，`governor_latency_p50_ms` 是最近请求耗时的中位数。Linux 上检查内存和文件描述符余量；资源不足时等待且不扣预算，资源数据未知时保持当前窗口并在状态中报告 `resource-unknown`。 |
| `OPENACE_EMBEDDING_BATCH_API` | 离线批车道:`on` = 大额嵌入改走服务商的 Batch API(目前只有 Voyage 形状支持;费用 -33%,服务端 12h 完成窗,崩溃后续作业不重复付费);默认 `off`。adapter 不支持批接口时启动即报错;旧取值 `voyage` 报迁移错误 |
| `OPENACE_EMBEDDING_BATCH_MIN_CHUNKS` | 批车道触发阈值(默认 `2000`):缺失量低于此走同步车道——几百个 chunk 分钟级就完了,不值得排 12h 窗 |
| `OPENACE_RERANK_BASE_URL` `_MODEL` `_API_KEY` | 精排的三项,规则与 embedding 相同、彼此独立(不共享 key 或地址)。形状:已知托管服务与未知地址都按通用 rerank 形状(`documents` → `results`/`data`,覆盖 Voyage、Cohere、Jina 与多数网关);自部署 TEI 需显式 `OPENACE_RERANK_ADAPTER=tei`(此时模型 id 可留空,由端点决定);`off` 显式放弃精排。语义已配而精排未配时结果携带 `rerank-unconfigured` 提示(`OPENACE_QUALITY_STRICT=on` 下升级为报错)。`_MAX_TOKENS` 是单请求送审 token 上限(默认 200000),超限候选按融合序跟随不送审 |
| `OPENACE_RERANK_DEGRADE` | 精排降级策略:`allow`(默认,放行并标 `[DEGRADED]`)/ `deny`(返回写明原因与环境变量的错误)。管精排调用失败、无效响应与 token 预算连一条都装不下;`rerank-unconfigured` 不归它管 |
| `OPENACE_RETRIEVAL_DEGRADE` | 已移除。配置了 embedding 后,查询嵌入失败、索引没有向量、向量文件不可用时检索一律报错,不再有返回纯词法结果的档位。设置为任何值时启动报错,删除该行即可;需要覆盖不足、索引不新鲜也报错时用 `OPENACE_QUALITY_STRICT=on` |
| `OPENACE_QUALITY_STRICT` | `on` = 质量严格档:语义链路任一缺口(覆盖 <100%、索引不是最新、语义迁移暂停、已配置的 rerank 未生效、rerank 未配置等)直接报错,同步与查询一致;显式 `OPENACE_RERANK_ADAPTER=off` 不算缺口;要求已配置 embedding。默认 `off`。结构化结果携带 `rerank_sent`/`embedding_profile` |
| `OPENACE_QUERY_BUILD_WAIT` | 查询等待在建索引的上界,**默认 `40s`**(先于主流 MCP 客户端的请求超时,冷仓首建期间的同步检索返回带构建进度的可行动错误,而非裸超时):超时后用已有索引作答并标 `index-building`;没有索引,或已有索引还没有任何向量(首建中)时返回带进度的错误;显式 `0` = 等到构建完成。调用方带截止时间时(MCP 工具调用默认 110 秒,daemon 模式经请求头传给 daemon),等待最晚在截止前 2 秒结束并返回带进度的错误;查询不再等待时构建照常继续 |
| `OPENACE_HEAVY_BUILD_SLOTS` | 同一用户在本机所有 openACE 进程之间共享的重型构建名额数,默认 `1`,整数且不小于 1,非法值启动报错。构建前按要切分的文件字节估算匿名内存峰值(每 800 字节约一个 chunk,每个 chunk 约 5.7 KiB),不低于 1 GiB 的是重型构建(约 34 万个 chunk 的仓库全部重新嵌入,按实测外推峰值约 1.8 GiB),先取名额再切分;名额被占时 `workspace_status` 的 `stage` 为 `queued`,`heavy_build` 写明估算峰值与名额持有者的进程号和工作区。已有索引的工作区,检索不为重型构建等待,先用已有索引作答并标 `index-building`;没有索引时按 `OPENACE_QUERY_BUILD_WAIT` 等待,超时报错里写明排队与持有者。名额文件在系统临时目录的 `openace-heavy-build-<uid>/` 下 |
| `OPENACE_MCP_TOOLS` | MCP 工具面:未设 = 只暴露 `codebase_retrieval`;`all` = 完整能力面;或逗号清单指定 |
| `OPENACE_RENDER_LINE_NUMBERS` | `1` = 检索结果围栏内逐行携带真实文件行号(`cat -n` 形状,Read-parity 试验面);默认关闭 |
| `OPENACE_FULL_RESULTS` | `detail=full` 时带正文返回的候选块数(按排名取前 N 个,其余只给标题行),默认 `20`;`0`=全部只给标题行。这是使用者侧配置,不是 AI 的调用参数;改动后重启 MCP 会话生效,不需要重启 daemon |
| `OPENACE_FRESHNESS_WINDOW` | 查询前复用最近一次扫描结果的时长(如 `30s`),期间不重扫工作区;留空(默认)每次查询都扫描;不接受 `0` |
| `OPENACE_ORPHAN_INDEX_TTL` | 源目录已不存在的索引子树(例如删掉的 worktree)在最后一次写入后保留多久,过期由 daemon 自动删除(默认 `24h`;`off` 关闭自动删除)。源目录的上一级也不存在(例如未挂载的盘)、读不到源目录或子树正被其他进程占用时不删;共享向量库不删。`openace-mcp daemon gc --dry-run` 直接读缓存列出各子树的源目录、大小与判定,不删除;`openace-mcp daemon gc` 由 daemon 立即按同样规则回收 |
| `OPENACE_WORKTREE_SEED` | git worktree 首次建索引时是否从主仓库已建好的索引起步(默认开启,`off` 关闭)。开启时把主仓库索引里不会再修改的分段文件硬链接过来(跨文件系统时复制),只为与主仓库内容不同的文件做增量,与主仓库相同的内容不再切分、不再送审嵌入;主仓库没有索引或配置不同时照旧全量构建 |
| `OPENACE_VECTOR_MEMORY_BUDGET` | 已移除。向量数据默认以 mmap 驻留，内存紧张时由内核回收文件页，检索只会变慢、结果不变。设置为非空且非 `0` 的值时启动报错，删除该行即可 |
| `OPENACE_MAX_FILE_BYTES` / `OPENACE_MAX_TEXT_FILE_BYTES` | 只收录通过二进制与 UTF-8 检查的文本文件,大小上限取两项的较大值;默认分别为 1 MiB、4 MiB,因此默认上限为 4 MiB。要降到 1 MiB 以下须同时调小两项,值为正整数字节数;非法值使用各自默认值。超过上限整篇不索引 |
| `OPENACE_CACHE_DIR` | 索引缓存根目录;默认用户缓存目录下的 `openace-mcp` |
| `OPENACE_TOOL_TIMEOUT` | 单次 MCP 工具调用的处理超时,默认 `110s` |
| `OPENACE_WATCH_*` / `OPENACE_RECONCILE_CONCURRENCY` | daemon 对已服务过的工作区做变更监测:`OPENACE_WATCH_MODE` `seen`(默认)/`off`;间隔默认 30s、去抖 2s、单次同步超时 5m、探测出错后退避 5s–2m、最多 64 个工作区;并行 reconcile worker 默认 2 |
| `OPENACE_TASK_QUEUE_SIZE` / `OPENACE_TASK_HISTORY_LIMIT` | 异步任务队列长度(默认 256,最大 4096)与保留的已完成任务数(默认 1024) |
| `OPENACE_GRAY_FEEDBACK` | `1` = instructions 追加灰度反馈协议:调用 AI 在任务收尾交付答案时,一次性汇总本次全部 openACE 调用的诊断(事实/效果/体验/耗时/bug 复现),不在每次调用后打断任务。默认关闭 |
| `OPENACE_PROVIDER_TIMEOUT` / `OPENACE_PROVIDER_MAX_RETRIES` | 单次 provider HTTP 请求的超时与单批重试上限(默认 `5`)。超时未设置时,建索引一侧(文档嵌入与 Batch API)每次最多等 `180s`,查询嵌入、维度探测与精排等 `60s`:大批文档请求在服务商那边可能要一分多钟,到点放弃后 openACE 会重发,而服务商照常为被放弃的那次计费。设置后两侧都用设置值;查询一侧另设了 `OPENACE_QUERY_PROVIDER_TIMEOUT` 时用后者。被放弃的请求按文档嵌入、查询嵌入、精排分别记次数与请求体字节数(`document_abandoned_requests`、`document_abandoned_bytes` 等,为 0 时不出现),见 `workspace_status` 的 `semantic.usage` 与 `daemon_status` 的 `provider_usage`,daemon 日志每次记一行;服务商没有返回这些请求的用量,代码与文档内容实测约 3.2–3.3 字节一个 token,可据此粗估 |
| `OPENACE_QUERY_PROVIDER_TIMEOUT` | 查询嵌入、维度探测与精排的单次超时(如 `15s`);未设置时用显式设置的 `OPENACE_PROVIDER_TIMEOUT`,两个都没设置时 `60s` |
| `OPENACE_MODE` | `auto` / `direct` / `manual-daemon`(默认 `auto`) |
| `OPENACE_CACHE_NAMESPACE` | cache 命名空间,隔离账号/tenant/测试批次 |
| `OPENACE_DAEMON_ADDR` / `OPENACE_DAEMON_LISTEN_ADDR` | shim 连接地址 / daemon 监听地址(默认 `127.0.0.1:8765`) |
| `OPENACE_DAEMON_TOKEN` | daemon HTTP 凭据。**默认自动生成随机 token**(0600 文件,wrapper 自动读取)——零配置即防多用户机上其他本地用户经回环端口读取你的索引;`off` 显式关闭(自担风险) |
| `OPENACE_TASK_WORKERS` | daemon 异步任务 worker 数(默认 `4`) |

daemon 只监听 loopback,不要直接暴露公网。引擎固定为 local-hybrid;legacy ACE 引擎已于 2026-08-04 删除,历史 `OPENACE_ENGINE=ace` 设置会得到明确报错。

wrapper 与 daemon 的一致性分两层,行为刻意不同:

- **build 过期**:升级后的 wrapper 在连接时自动接管旧 daemon——SIGTERM 请求优雅停机,等它退出,再启动新的,全程实测 0.1 秒;嵌入进度有断点日志,付过费的向量一条不丢。接管前先判断谁新谁旧:源码构建比较 vcs 提交时间,`go install` 装的模块构建比较伪版本里的提交时间或正式 tag 的版本序;两边判断不出先后(例如 `v0.2.0` 之前装的 `@main` 二进制,版本号以 `v0.0.0-` 开头,对上 tag 版本的新 wrapper)就不接管,错误文本给出旧 daemon 的 pid,手动停一次即可。Windows 没有对应的信号语义,保持显式报错,错误文本里同样带 pid 和一条可复制的修复命令。
- **provider/降级 env 变了**:wrapper 按配置指纹拒绝复用并列出差异。将本会话配置改成与共享 daemon 一致,或使用独立的 `OPENACE_DAEMON_ADDR`;只有所有会话都要切换配置时才停共享 daemon。

**升级不打断 IDE 会话**(Unix)。升级后,开着的 MCP 会话在下一次调用时发现 daemon 已换代,wrapper 就原地 exec 磁盘上的新版自身:进程号不变,标准流不断,触发的那条请求被保存下来由新进程重放,管线里排队的请求也一并带过去。你看到的只是一次正常应答。自愈失败时——比如磁盘二进制反而旧于 daemon——按原样返回可行动硬错,30 秒冷却防止 exec 打转。Windows 无 exec 语义,保持"重启 MCP 会话"提示。

## 按场景选配置

环境变量的说明见上表与 `.env.example`,这里只给三组常用组合。

- **结果完整性优先**——审计、事实核查这类"宁可报错,不要部分结果"的任务。配置了 embedding 后,语义路跑不了本来就报错;再设 `OPENACE_QUALITY_STRICT=on`,语义覆盖不足、已发现的索引陈旧、精排没有生效也直接报错。只想让精排失败报错时设 `OPENACE_RERANK_DEGRADE=deny`。模型服务永久拒绝的片段不计入覆盖率分母,在 `provider_rejected_files` 中单独列出;因此 100% 覆盖率和 strict 检索成功都不代表这些片段已取得向量。
- **大仓高频查询**——每次查询前有一轮内联重扫,成本随文件数线性涨,接近十万文件的仓库实测 1.5 秒起步。设 `OPENACE_FRESHNESS_WINDOW=30s`,窗口内的查询跳过重扫,同档实测 p50 降到 0.4 秒。窗口从最近一次成功构建的开始时刻起算:构建超过窗口时,下一次查询会重新扫描;构建较短时,扫描之后发生的改动仍可能要等窗口到期后再次扫描和构建才可见。扫描与嵌入也需要时间,不能保证落盘后 30 秒内能检索到。窗口内尚未扫描到的改动也不会显示陈旧标记;需要立即核对改动时先显式同步工作区。
- **多个 worktree 并行**——每个 worktree 是独立的工作区,第一次检索前要完整建一遍索引,建好之前检索返回错误。新建 worktree 后先调一次 `start_sync_workspace`,让首次构建在 agent 开始检索之前就跑起来。与已建索引的目录内容相同的片段直接复用已有向量,不重复付费,从主干最新代码拉出的 worktree 复用得最多。worktree 删除后,它的索引子树仍留在缓存目录里,实测每份几百 MB 到 2 GB:在 `daemon_status` 给出的 `cache_dir` 下的 `default/engines/local-hybrid/` 里按目录名找到它(子树中的 `stat-snapshot.json` 记录了源目录),确认不再使用后删除;daemon 也会在源目录消失超过 `OPENACE_ORPHAN_INDEX_TTL`(默认 24 小时)后自动删除,`openace-mcp daemon gc --dry-run` 可先看会删哪些。
- **候选被噪声淹没**——运行日志、构建产物、实验残留这类目录一多,宽泛查询的候选位就被它们挤掉。用 `.openaceignore` 逐目录排掉,偶尔要查再用 `!pattern` 精确放行。这些规则决定索引面,比事后在查询里过滤省得多。

## 排障提示

- **某个目录整体检索不到**:文件选择遵循逐目录的 `.gitignore` / `.ignore` / `.openaceignore`,内置敏感文件 denylist 先于一切。最常见的一种:根 `.gitignore` 忽略了 `docs/`,git 惯例把私有或生成内容排除在版本库外,索引跟着跳过了。解法一行:在 `.openaceignore` 里加 `!docs/`。不确定哪个目录被排除?看 `workspace_status` 的 `top_level_file_counts`,预期目录缺失或计数为 0 就是被排除了,不用做对照实验。
- **索引速度慢**：先用 `workspace_status` 或 `task_status` 确认当前阶段、进度和 provider 状态。嵌入并发按成功吞吐与过载自动调整；窗口长时间未被用满且未测得吞吐增益时，保留已有判断，等待输入恢复后再比较。检查显式 `OPENACE_EMBEDDING_RPM_BUDGET`、`OPENACE_EMBEDDING_TPM_BUDGET` 和状态中的资源等待原因。`OPENACE_EMBEDDING_MAX_CONCURRENCY` 已退役，启用语义 provider 时设置它会报错，应移除此变量。
- **客户端找不到命令**:`command` 写绝对路径(`~/go/bin/openace-mcp` 等);IDE 启动子进程不经过 shell,环境变量占位符不展开。
- **升级不生效**:Unix 上重跑 `go install` 就完事,旧 daemon 会被自动接管,开着的会话下次调用自动跟上;`daemon_status` 能核对两边的 build。Windows 仍需手动:停旧 daemon,重启 MCP 会话。
- **改了 provider env 没反应**:确认重启了 MCP 会话;`daemon_status` 可查当前 daemon 的 build、配置指纹与指纹组成项(`engine_profile_components`)。
- **报 `engine profile ... != ...`**:本会话的配置与正在运行的共享 daemon 不一致,报错会逐项列出不同的设置与两边的取值。共享 daemon 服务所有连到同一地址的会话:把本会话的 `OPENACE_*` 配置改成与它一致,或用 `OPENACE_DAEMON_ADDR` 给本会话另起一个地址;只有所有会话都要换成新配置时才停共享 daemon。
- **报 `did not respond within`**:daemon 在超时内没有响应,通常是正在构建大仓索引或正在重启。先用 `daemon_status` / `workspace_status` 查看,再重试;不要为此停掉共享 daemon,其他会话也在用它。
- **WSL/Windows 混用**:WSL 里复用 Windows daemon 时传 `D:\project` 或 `/mnt/d/project` 均可(自动规范化);非 WSL 的 POSIX 路径会被拒绝,避免产生无效 workspace 身份。
- **`provider_profile_id` 报错**:该参数属已退役 legacy 引擎,删除即可。

## 本地开发

```bash
go test ./...
go vet ./...
go test -race ./internal/daemon ./internal/mcp ./internal/workspace
# 发布形态构建(语法子集,~30MB;省略 -tags 为全语法 ~49MB)
go build -tags "grammar_subset,grammar_subset_python,grammar_subset_typescript,grammar_subset_tsx,grammar_subset_javascript,grammar_subset_java,grammar_subset_rust,grammar_subset_c,grammar_subset_cpp,grammar_subset_c_sharp,grammar_subset_kotlin,grammar_subset_ruby,grammar_subset_php" ./cmd/openace-mcp ./cmd/openace-daemon
```

## License

MIT License. Copyright (c) 2026 aomanoh.
