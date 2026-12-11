package workspace

import (
	"fmt"
	"strings"
	"testing"
)

type benchMatchPath struct {
	rel   string
	isDir bool
}

var benchMatchSink bool

// buildCommonBenchmarkRuleStack 构造约 100 条不含 ** 的常见规则组成的两层规则栈：
// 根层包含内置默认忽略清单、典型根 .gitignore（字面名、后缀/前缀通配、以 / 开头、
// 路径模式且至少 5 条路径模式超过 32 字节）与少量 .openaceignore；
// 第二层为子目录 services/billing 下的十余条规则。
func buildCommonBenchmarkRuleStack() ruleStack {
	rootGit := strings.Join([]string{
		// 字面目录名与文件名
		"vendor/",
		"out/",
		"logs/",
		"artifacts/",
		"gen/",
		"third_party/",
		"testdata_tmp/",
		"snapshots_tmp/",
		"storybook-static/",
		".DS_Store",
		"Thumbs.db",
		"coverage.out",
		"npm-debug.log",
		"yarn-error.log",
		"pnpm-debug.log",
		"dump.rdb",
		"celerybeat-schedule",
		".eslintcache",
		".stylelintcache",
		"tags",
		"TAGS",
		"cscope.out",
		"compile_commands.json",
		// 后缀与常见通配模式
		"*.log",
		"*.tmp",
		"*.bak",
		"*.swp",
		"*.swo",
		"*.orig",
		"*.pyc",
		"*.pyo",
		"*.class",
		"*.o",
		"*.a",
		"*.so",
		"*.dylib",
		"*.dll",
		"*.exe",
		"*.test",
		"*.prof",
		"*.trace",
		"*.map",
		"*.min.js",
		"*.min.css",
		"*.sqlite",
		"*.pid",
		"build-*",
		"cache_*",
		"tmp_*",
		"*.generated.go",
		"*.pb.go",
		// 以 / 开头的锚定模式
		"/dist",
		"/bin/",
		"/release/",
		"/var/run/",
		"/pkg/mod/",
		"/*.local",
		"/local.settings.json",
		"/coverage-report/",
		// 含 / 的路径模式（含多条长度 > 32 字节的模式，用于检验 hasPathPrefix 零分配）
		"docs/build",
		"docs/generated/",
		"web/public/assets/",
		"scripts/local/",
		"internal/testdata/snapshots/",
		"services/billing/generated/protobuf/output",
		"packages/frontend/compiled/bundles/production",
		"infra/terraform/environments/staging/artifacts",
		"fixtures/eval-runner/offline-cases/release-snapshots",
		"/deployments/kubernetes/overlays/local-development/secrets",
		"tools/benchmarks/fixtures/large-workspace/cache-output/",
		"modules/analytics/pipelines/intermediate/checkpoints",
		// 否定规则
		"!important.log",
		"!docs/build/README.md",
	}, "\n")

	rootOpenace := strings.Join([]string{
		"!docs/generated/index.md",
		"scratch/private/",
	}, "\n")

	subGit := strings.Join([]string{
		"local-cache/",
		"fixtures-out/",
		"*.snap",
		"*.local",
		"*.fixture.tmp",
		"tmp-*",
		"/generated/",
		"/bin/worker",
		"internal/mocks/generated_client_mocks_v2",
		"testdata/golden/regression_snapshots_output",
		"!keep.snap",
		"!important.local",
	}, "\n")

	subOpenace := strings.Join([]string{
		"!generated/schema.md",
		"internal/scratch/",
	}, "\n")

	rootRules := parseIgnoreRulesWithBase(defaultIgnoreRuleData, "", ignoreLayerDefault)
	rootRules = append(rootRules, parseIgnoreRulesWithBase(rootGit, "", ignoreLayerGit)...)
	rootRules = append(rootRules, parseIgnoreRulesWithBase(rootOpenace, "", ignoreLayerOpenace)...)

	subRules := parseIgnoreRulesWithBase(subGit, "services/billing", ignoreLayerGit)
	subRules = append(subRules, parseIgnoreRulesWithBase(subOpenace, "services/billing", ignoreLayerOpenace)...)

	return ruleStack{
		{dirRel: "", rules: rootRules},
		{dirRel: "services/billing", rules: subRules},
	}
}

// buildCommonBenchmarkPaths 构造 200 条 4 到 6 层深、已规范化的路径（含多条长于 40 字节的路径），
// 覆盖命中与未命中、子目录规则栈内与栈外、文件与目录。
func buildCommonBenchmarkPaths() []benchMatchPath {
	seedPaths := []benchMatchPath{
		// services/billing 之下（触发第二层规则栈，4-6 层，多条超过 40 字节）
		{"services/billing/internal/handler/invoice.go", false},
		{"services/billing/internal/handler/invoice_test.go", false},
		{"services/billing/internal/repository/ledger/store.go", false},
		{"services/billing/internal/ledger/migrations/001.sql", false},
		{"services/billing/internal/service/subscription/reconciler.go", false},
		{"services/billing/internal/service/subscription/reconciler_test.go", false},
		{"services/billing/internal/worker/settlement/batch_processor.go", false},
		{"services/billing/internal/mocks/generated_client_mocks_v2/client.go", false},
		{"services/billing/testdata/golden/regression_snapshots_output/case1.json", false},
		{"services/billing/generated/protobuf/output/billing.pb.go", false},
		{"services/billing/generated/schema.md", false},
		{"services/billing/internal/handler/debug.log", false},
		{"services/billing/internal/handler/important.log", false},
		{"services/billing/internal/handler/output.snap", false},
		{"services/billing/internal/handler/keep.snap", false},
		{"services/billing/internal/handler/dev.local", false},
		{"services/billing/internal/handler/important.local", false},
		{"services/billing/internal/scratch/notes/draft.md", false},
		{"services/billing/local-cache/shards/part_01/data.bin", false},
		{"services/billing/internal/worker/settlement", true},
		// 其他模块 4-6 层路径（含多条 > 40 字节，验证未命中时遍历全部规则也零分配）
		{"services/orders/internal/domain/checkout/calculator.go", false},
		{"services/orders/internal/domain/checkout/validator.go", false},
		{"services/orders/internal/transport/grpc/server_interceptor.go", false},
		{"services/orders/internal/storage/postgres/transaction_manager.go", false},
		{"services/identity/internal/oauth/tokens/verifier.go", false},
		{"services/identity/internal/oauth/tokens/refresh_store.go", false},
		{"packages/frontend/src/components/dashboard/metrics_panel.tsx", false},
		{"packages/frontend/compiled/bundles/production/app.bundle.js", false},
		{"packages/frontend/node_modules/react/cjs/react.production.js", false},
		{"infra/terraform/environments/staging/network/main.tf", false},
		{"infra/terraform/environments/staging/artifacts/plan.out", false},
		{"fixtures/eval-runner/offline-cases/release-snapshots/before/report.json", false},
		{"deployments/kubernetes/overlays/local-development/config/cm.yaml", false},
		{"deployments/kubernetes/overlays/local-development/secrets/app.yaml", false},
		{"tools/benchmarks/fixtures/large-workspace/source/entry.go", false},
		{"tools/benchmarks/fixtures/large-workspace/cache-output/run1.dat", false},
		{"modules/analytics/pipelines/intermediate/stages/aggregate.py", false},
		{"modules/analytics/pipelines/intermediate/checkpoints/step42.bin", false},
		{"docs/build/reference/api/overview.md", false},
		{"docs/generated/api/v2/index.md", false},
		{"internal/workspace/scanner/rules/matcher_helpers.go", false},
		{"internal/workspace/scanner/rules/testdata", true},
		{"web/public/assets/icons/v2/logo.svg", false},
		{"cmd/openace-daemon/internal/lifecycle/graceful_shutdown.go", false},
		{"cmd/openace-mcp/internal/protocol/stdio/framing.go", false},
	}

	paths := make([]benchMatchPath, 0, 200)
	paths = append(paths, seedPaths...)

	// 补齐到 200 条 4 到 6 层深、已规范化的路径
	prefixes := []string{
		"services/billing/internal/domain/ledger",
		"services/billing/internal/http/v2",
		"services/orders/internal/service/fulfillment",
		"services/catalog/internal/indexing/pipeline",
		"packages/frontend/features/workspace/panels",
		"internal/localengine/index/segment/reader",
		"modules/analytics/pipelines/reporting/daily",
		"tools/benchmarks/fixtures/large-workspace/corpus",
	}
	suffixes := []string{
		"handler_%03d.go",
		"service_%03d_test.go",
		"model_%03d.generated.go",
		"audit_%03d.log",
		"snapshot_%03d.snap",
		"cache_%03d.tmp",
		"readme_%03d.md",
		"worker_%03d.ts",
	}
	for i := 0; len(paths) < 200; i++ {
		prefix := prefixes[i%len(prefixes)]
		suffix := fmt.Sprintf(suffixes[i%len(suffixes)], i)
		isDir := i%11 == 0
		if isDir {
			paths = append(paths, benchMatchPath{
				rel:   fmt.Sprintf("%s/sub_%03d", prefix, i),
				isDir: true,
			})
		} else {
			paths = append(paths, benchMatchPath{
				rel:   prefix + "/" + suffix,
				isDir: false,
			})
		}
	}
	return paths
}

func TestRuleStackMatchDoesNotAllocate(t *testing.T) {
	stack := buildCommonBenchmarkRuleStack()
	paths := buildCommonBenchmarkPaths()

	var totalRules, longPathRules int
	for _, frame := range stack {
		totalRules += len(frame.rules)
		for _, r := range frame.rules {
			if hasDoubleStarSegment(r.pattern) {
				t.Fatalf("allocation test fixture must not contain ** rule: %q", r.pattern)
			}
			if (strings.Contains(r.pattern, "/") || r.anchored) && len(r.pattern) > 32 {
				longPathRules++
			}
		}
	}
	if totalRules < 90 {
		t.Fatalf("expected ~100 rules, got %d", totalRules)
	}
	if longPathRules < 5 {
		t.Fatalf("expected at least 5 path patterns longer than 32 bytes, got %d", longPathRules)
	}

	// 校验测试路径均为 4 到 6 层且包含超过 40 字节的路径
	var longPaths int
	for _, p := range paths {
		depth := strings.Count(p.rel, "/") + 1
		if depth < 4 || depth > 6 {
			t.Fatalf("expected 4-6 path segments, got %d for %q", depth, p.rel)
		}
		if len(p.rel) > 40 {
			longPaths++
		}
	}
	if longPaths < 10 {
		t.Fatalf("expected paths longer than 40 bytes, got %d", longPaths)
	}

	// 对每条路径单独用 AllocsPerRun(200, ...) 检验，确保任意一条都不发生堆分配
	for _, p := range paths {
		allocs := testing.AllocsPerRun(200, func() {
			benchMatchSink = stack.Match(p.rel, p.isDir)
		})
		if allocs != 0 {
			t.Fatalf("stack.Match(%q, %v) allocated %.2f times/run (want 0); totalRules=%d", p.rel, p.isDir, allocs, totalRules)
		}
	}
}

func BenchmarkRuleStackMatch(b *testing.B) {
	stack := buildCommonBenchmarkRuleStack()
	paths := buildCommonBenchmarkPaths()
	n := len(paths)

	b.ReportAllocs()
	b.ResetTimer()
	var matched bool
	for i := 0; i < b.N; i++ {
		p := paths[i%n]
		matched = stack.Match(p.rel, p.isDir)
	}
	benchMatchSink = matched
}
