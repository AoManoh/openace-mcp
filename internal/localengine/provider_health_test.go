package localengine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestProviderHealthReportsForbidden：provider 对每个嵌入请求都返回 403 时，
// ProviderHealth 的索引嵌入路径为 backoff，带连续失败次数、最近失败时刻、
// 服务商原文与 key 末四位；精排未配置时不输出精排路径。daemon_status 据此直接
// 显示 provider 故障。
func TestProviderHealthReportsForbidden(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"detail":"Forbidden"}`))
	}))
	t.Cleanup(ts.Close)
	opts := embedOptions(ts.URL, 8, 4, "policy-model")
	opts.Embedding.APIKey = "pa-test-only-key-ABCD"
	e := newTestEngineWith(t, opts)
	root := newFixtureWorkspace(t)
	_, _ = e.Sync(context.Background(), syncRequest(root))

	health := e.ProviderHealth()
	got := health.Embedding
	if got == nil || got.State != "backoff" || got.ConsecutiveFailures == 0 || got.LastFailureAt == nil {
		t.Fatalf("索引嵌入路径应为 backoff 并带失败次数与时刻: %+v", got)
	}
	if !strings.Contains(got.LastError, "403 Forbidden") || got.KeySuffix != "ABCD" {
		t.Fatalf("应带服务商原文与 key 末四位: %+v", got)
	}
	if strings.Contains(got.LastError, "pa-test-only-key") {
		t.Fatalf("状态里不应出现完整 key: %q", got.LastError)
	}
	if health.Query == nil || health.Query.KeySuffix != "ABCD" {
		t.Fatalf("查询嵌入路径应输出且带 key 末四位: %+v", health.Query)
	}
	if health.Rerank != nil {
		t.Fatalf("精排未配置时不应输出精排路径: %+v", health.Rerank)
	}
}
