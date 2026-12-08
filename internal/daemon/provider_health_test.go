package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/AoManoh/openace-mcp/internal/engine"
)

// healthSyncer 模拟自述 provider 健康状态的服务。
type healthSyncer struct {
	profiledSyncer
	health engine.ProviderHealth
}

func (s healthSyncer) ProviderHealth() engine.ProviderHealth { return s.health }

// TestDaemonStatusProviderHealth：daemon 状态带 provider_health（各调用路径的
// 熔断器状态、最近一次失败与 key 末四位），服务不自述时不输出该字段。provider
// 持续拒绝请求时，只看 daemon_status 就能发现，不必等检索报错。
func TestDaemonStatusProviderHealth(t *testing.T) {
	useTempTaskStore(t)
	profiled := profiledSyncer{identifiableSyncer: identifiableSyncer{id: engine.EngineLocalHybrid}, profile: "abc123def456"}
	failedAt := time.Date(2026, 12, 8, 6, 53, 48, 0, time.UTC)
	health := engine.ProviderHealth{Query: &engine.ProviderPathHealth{
		State: "backoff", ConsecutiveFailures: 2, LastFailureAt: &failedAt, KeySuffix: "ABCD",
		LastError: "request refused by the provider (403 Forbidden)",
	}}
	server := NewServer(healthSyncer{profiledSyncer: profiled, health: health})
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	status := server.statusSnapshot(context.Background())
	if status.ProviderHealth == nil || status.ProviderHealth.Query == nil || status.ProviderHealth.Query.State != "backoff" || status.ProviderHealth.Query.KeySuffix != "ABCD" {
		t.Fatalf("daemon 状态应带 provider_health: %+v", status.ProviderHealth)
	}
	plain := NewServer(profiled)
	t.Cleanup(func() { _ = plain.Shutdown(context.Background()) })
	if got := plain.statusSnapshot(context.Background()).ProviderHealth; got != nil {
		t.Fatalf("不自述健康状态的服务不应输出该字段: %+v", got)
	}
}
