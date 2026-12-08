package reliability

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// 本文件固定 401 与 403 两种拒绝的错误文本。无效 key 返回 401；key 有效而
// 组织被停用（例如账单未付）、模型没有对该 key 开通或来源网络被禁时，服务商
// 返回 403，例如 Voyage 对停用组织的每个请求都返回 {"detail":"Forbidden"}。
// 403 的文本不提示检查 key，而是写明这通常表示 key 已被识别、请求被服务商
// 拒绝（有些网关对无效 key 也返回 403，所以只说“通常”），要去 provider
// 控制台核对这几类原因。

func classifyBody(status int, body string) *CallError {
	return ClassifyHTTPResponse(&http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))})
}

// TestClassify401KeepsKeyHint 断言 401 仍归为 ClassAuth，文本提示检查 key。
func TestClassify401KeepsKeyHint(t *testing.T) {
	err := classifyBody(http.StatusUnauthorized, `{"detail":"Provided API key is invalid."}`)
	if err.Class != ClassAuth {
		t.Fatalf("401 应归为 ClassAuth，实际 %s", err.Class)
	}
	if !strings.Contains(err.Message, "check the configured API key") || !strings.Contains(err.Message, "Provided API key is invalid.") {
		t.Fatalf("401 文本应提示检查 key 并带上服务商原文，实际 %q", err.Message)
	}
}

// TestClassify403PointsToProviderAccount 断言 403 仍归为 ClassAuth（不重试、按认证类
// 退避，reason 记号 query-embedding-failed(auth) 不变），但文本不再让人检查 key，
// 而是写明这通常表示 key 已被识别、请求被服务商拒绝，并列出要在控制台核对的
// 几类原因。
func TestClassify403PointsToProviderAccount(t *testing.T) {
	err := classifyBody(http.StatusForbidden, `{"detail":"Forbidden"}`)
	if err.Class != ClassAuth {
		t.Fatalf("403 应归为 ClassAuth，实际 %s", err.Class)
	}
	if strings.Contains(err.Message, "check the configured API key") {
		t.Fatalf("403 文本不应提示检查 key，实际 %q", err.Message)
	}
	for _, want := range []string{"refused", "usually means the API key was recognized", "suspended", "unpaid", "source IP", `{"detail":"Forbidden"}`} {
		if !strings.Contains(err.Message, want) {
			t.Fatalf("403 文本缺少 %q，实际 %q", want, err.Message)
		}
	}
	if got := err.Error(); !strings.HasPrefix(got, "provider auth (HTTP 403): ") {
		t.Fatalf("Error() 前缀应保持 provider auth (HTTP 403)，实际 %q", got)
	}
}

// TestClassify403BillingStillQuota 断言 403 正文写明账单或余额时仍归为 ClassQuota。
func TestClassify403BillingStillQuota(t *testing.T) {
	err := classifyBody(http.StatusForbidden, `{"detail":"Your billing balance is insufficient"}`)
	if err.Class != ClassQuota {
		t.Fatalf("带账单字样的 403 应归为 ClassQuota，实际 %s", err.Class)
	}
}
