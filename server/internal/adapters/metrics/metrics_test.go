package metrics_test

// /metrics 观测面单测：文本格式、四组族的输出形状、装饰器透传语义，
// 以及队列查询失败时端点照常服务（观测故障不得传染 HTTP 面）。
//
// 真库 e2e 在 cmd/server（装配整链后抓取）；本文件只测收集器本身。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/metrics"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
)

func newMetrics() *metrics.Metrics {
	return metrics.New(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// scrape 抓一次端点：返回状态码与文本体。
func scrape(t *testing.T, m *metrics.Metrics) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Code, rec.Body.String()
}

// denyAll 是恒拒绝的令牌桶替身：拒绝计数与等待建议都取自它。
type denyAll struct{ waits time.Duration }

func (d denyAll) Admit(string, time.Time) bool { return false }

func (d denyAll) RetryAfter(string, time.Time) time.Duration { return d.waits }

// allowAll 是恒放行替身：放行路径不得产生拒绝计数。
type allowAll struct{}

func (allowAll) Admit(string, time.Time) bool { return true }

func (allowAll) RetryAfter(string, time.Time) time.Duration { return 0 }

// 端到端形状：四组族在同一次抓取里全部可见，格式为 Prometheus 文本。
func TestHandlerServesAllFourFamilies(t *testing.T) {
	m := newMetrics()

	m.Settle().ObserveSettle(`success`, 2*time.Second)
	m.Settle().ObserveSettle(`success`, 4*time.Second)
	m.Settle().ObserveSettle(`transient`, time.Second)
	m.Delivery().ObserveDelivery("email", `sent`, 300*time.Millisecond)
	gate := m.WrapRate(denyAll{waits: 5 * time.Second})
	for i := 0; i < 3; i++ {
		if gate.Admit("eg-9", time.Unix(1000, 0)) {
			t.Fatal("denyAll 不该放行")
		}
	}
	m.RegisterQueue(func(context.Context) (coreschedule.QueueCounts, error) {
		return coreschedule.QueueCounts{Inflight: 3, Due: 2, TodayFinal: 9, Retrying: 1}, nil
	})

	code, body := scrape(t, m)
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d, want 200", code)
	}
	// 结论词×计数、直方图、按出口拒绝、渠道×结果、四水位 gauge。
	for _, want := range []string{
		`# HELP yiban_worker_settle_total`,
		`yiban_worker_settle_total{outcome="success"} 2`,
		`yiban_worker_settle_total{outcome="transient"} 1`,
		`yiban_worker_settle_duration_seconds_count{outcome="success"} 2`,
		`yiban_egress_rate_rejections_total{egress="eg-9"} 3`,
		`yiban_notify_delivery_total{channel="email",result="sent"} 1`,
		`yiban_notify_delivery_duration_seconds_count{channel="email"} 1`,
		`yiban_queue_inflight 3`,
		`yiban_queue_due 2`,
		`yiban_queue_today_final 9`,
		`yiban_queue_retrying 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("响应缺少指标行 %q", want)
		}
	}
	// 文本格式谓词：注释行与样本行都带族名前缀即可被 promtool 接受；
	// 这里钉住 Content-Type（Prometheus 抓取侧的硬判据）。
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("Content-Type = %q, want text/plain 前缀", ct)
	}
}

// 放行路径零拒绝计数；RetryAfter 原样透传装饰对象的答案。
func TestRateGatePassesThrough(t *testing.T) {
	m := newMetrics()
	gate := m.WrapRate(allowAll{})
	if !gate.Admit("eg-1", time.Unix(0, 0)) {
		t.Fatal("Admit 结果被装饰器改变")
	}
	if got := gate.RetryAfter("eg-1", time.Unix(0, 0)); got != 0 {
		t.Fatalf("RetryAfter = %v, want 透传 0", got)
	}
	_, body := scrape(t, m)
	if strings.Contains(body, "yiban_egress_rate_rejections_total{") {
		t.Fatalf("放行不应产生拒绝样本:\n%s", body)
	}
	// 恒拒绝桶：等待建议同样透传。
	deny := m.WrapRate(denyAll{waits: 7 * time.Second})
	if got := deny.RetryAfter("eg-1", time.Unix(0, 0)); got != 7*time.Second {
		t.Fatalf("RetryAfter = %v, want 7s", got)
	}
}

// 队列源报错：本轮跳过、其余族照常；下一轮自愈。
func TestQueueSourceFailureSkipsRound(t *testing.T) {
	var fail bool
	m := newMetrics()
	m.RegisterQueue(func(ctx context.Context) (coreschedule.QueueCounts, error) {
		// 自带超时是收集器的契约：源必须能看到 deadline。
		if _, ok := ctx.Deadline(); !ok {
			t.Error("queue source 未收到带超时的 ctx")
		}
		if fail {
			return coreschedule.QueueCounts{}, errors.New("db down")
		}
		return coreschedule.QueueCounts{Inflight: 1, Due: 0, TodayFinal: 2, Retrying: 0}, nil
	})
	m.Settle().ObserveSettle(`success`, time.Second)

	fail = true
	code, body := scrape(t, m)
	if code != http.StatusOK {
		t.Fatalf("源故障时状态码 = %d, want 200", code)
	}
	if strings.Contains(body, "yiban_queue_inflight") {
		t.Error("源故障轮仍输出了队列族")
	}
	if !strings.Contains(body, `yiban_worker_settle_total{outcome="success"} 1`) {
		t.Error("源故障波及了结算族")
	}

	fail = false
	_, body = scrape(t, m)
	if !strings.Contains(body, "yiban_queue_inflight 1") {
		t.Error("队列族没有随下一轮自愈")
	}
}

// 跳过档（dur=0）只计数不产时延样本：直方图不得掺入假零。
func TestDeliveryZeroDurationNoHistogram(t *testing.T) {
	m := newMetrics()
	m.Delivery().ObserveDelivery("inbox", `skipped`, 0)
	_, body := scrape(t, m)
	if !strings.Contains(body, `yiban_notify_delivery_total{channel="inbox",result="skipped"} 1`) {
		t.Errorf("跳过档缺计数行:\n%s", body)
	}
	if strings.Contains(body, `yiban_notify_delivery_duration_seconds_count{channel="inbox"}`) {
		t.Errorf("dur=0 不应产时延样本:\n%s", body)
	}
}

// 装配缺失在构造期即炸：宁可 panic 也不留一个静默失效的观测面。
func TestConstructorGuardsPanic(t *testing.T) {
	mustPanic := func(name string, f func()) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s 未按预期 panic", name)
			}
		}()
		f()
	}
	m := newMetrics()
	mustPanic("WrapRate(nil)", func() { m.WrapRate(nil) })
	mustPanic("RegisterQueue(nil)", func() { m.RegisterQueue(nil) })
}
