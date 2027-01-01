// Package metrics 是 /metrics 观测面：四组埋点的 prometheus 实现。
//
// # 功能
// 提供结算观测（app/worker.SettleObserver 的结构实现）、投递观测
// （app/notify.DeliveryObserver 同款）、按出口计拒绝的限速装饰器，
// 以及抓取时查询的队列积压 Collector。Handler() 交出 /metrics 的
// http.Handler，由 entry/router 挂在引擎上，不进契约。
//
// # 归属
// 全仓唯一允许 import prometheus 的包（守卫测试钉住，core 与 app
// 零 prometheus）；消费者只见各自窄接口，装配在 assembly 完成。
//
// # 口径
// 私有 registry：不碰 DefaultRegisterer，进程内测试互不串扰。
// 标签只取闭集词表与出口 id：不携带姓名、邮箱、任务文本。
// 队列族每 scrape 查一次只读 SQL：无后台 goroutine、无陈旧缓存，
// 抓取频率按同机 cron 分钟级设定，库面压力可忽略。
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coreschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
)

// namespace 是全部指标族的共同前缀：与同机其他 exporter 不撞名。
const namespace = "yiban"

// settleBuckets 覆盖一次真实尝试的耗时域：快速拒绝在秒级以内，
// 预算截断在 0.8×租约（缺省 96s）附近，上界留到 128s。
var settleBuckets = prometheus.ExponentialBuckets(0.5, 2, 9) // 0.5s…128s

// deliveryBuckets 覆盖一次发送端口调用的耗时域：SMTP 与 webhook
// 都在投递超时（deliveryTimeout）之内，秒级到分钟级。
var deliveryBuckets = prometheus.ExponentialBuckets(0.1, 2, 9) // 0.1s…25.6s

// Metrics 是一个进程的埋点集合：私有 registry 加四组指标。
// 零值不可用，必须经 New 构造。
type Metrics struct {
	registry *prometheus.Registry
	log      *slog.Logger

	settle   *settleObserver
	delivery *deliveryObserver

	settleTotal      *prometheus.CounterVec
	settleDuration   *prometheus.HistogramVec
	batchDuration    *prometheus.HistogramVec
	rateRejections   *prometheus.CounterVec
	deliveryTotal    *prometheus.CounterVec
	deliveryDuration *prometheus.HistogramVec
}

// New 构造埋点集合并注册前三组（计数器与直方图都是声明即注册；
// 队列族要等仓储就绪，经 RegisterQueue 追加）。
func New(logger *slog.Logger) *Metrics {
	if logger == nil {
		logger = slog.Default()
	}
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		log:      logger,
		settleTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "worker", Name: "settle_total",
			Help: "结算结论计数，按结论词；含退避重试等非终态档。",
		}, []string{"outcome"}),
		settleDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "worker", Name: "settle_duration_seconds",
			Help:    "一次尝试（发现＋提交）耗时分布，按结论词。",
			Buckets: settleBuckets,
		}, []string{"outcome"}),
		batchDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "worker", Name: "batch_duration_seconds",
			Help:    "单批 Step 入口到结算完成耗时分布，按是否满批（full/partial）。",
			Buckets: settleBuckets,
		}, []string{"fill"}),
		rateRejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "egress", Name: "rate_rejections_total",
			Help: "出口令牌桶拒绝取额次数；执行面与交互面共用同一装饰实例。",
		}, []string{"egress"}),
		deliveryTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "notify", Name: "delivery_total",
			Help: "通知投递账本结论计数，按渠道×结果（sent/failed/skipped）。",
		}, []string{"channel", "result"}),
		deliveryDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "notify", Name: "delivery_duration_seconds",
			Help:    "一次发送端口调用耗时，按渠道；skipped 行不产样本。",
			Buckets: deliveryBuckets,
		}, []string{"channel"}),
	}
	m.registry.MustRegister(
		m.settleTotal, m.settleDuration, m.batchDuration, m.rateRejections,
		m.deliveryTotal, m.deliveryDuration,
	)
	m.settle = &settleObserver{total: m.settleTotal, duration: m.settleDuration}
	m.delivery = &deliveryObserver{total: m.deliveryTotal, duration: m.deliveryDuration}
	return m
}

// Handler 返回 /metrics 的 HTTP 端点（Prometheus 文本格式）。
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// SettleObserver 是 app/worker.SettleObserver 的结构形状。
// 端口声明留在消费者包，本包只按方法集匹配，不 import app 层。
type SettleObserver interface {
	ObserveSettle(outcome string, dur time.Duration)
}

// DeliveryObserver 是 app/notify.DeliveryObserver 的结构形状，同上。
type DeliveryObserver interface {
	ObserveDelivery(channel, result string, dur time.Duration)
}

// Settle 交出结算观测实现，供 assembly 注入 appworker.Deps.Settle。
func (m *Metrics) Settle() SettleObserver { return m.settle }

// Delivery 交出投递观测实现，供 assembly 注入 DispatcherDeps.Delivery。
func (m *Metrics) Delivery() DeliveryObserver { return m.delivery }

// ObserveBatch 记录单批 Step 耗时：fill 只取 full/partial 两个闭集值。
func (m *Metrics) ObserveBatch(dur time.Duration, full bool) {
	fill := "partial"
	if full {
		fill = "full"
	}
	m.batchDuration.WithLabelValues(fill).Observe(dur.Seconds())
}

// settleObserver 是结果词×耗时族。观测是旁路：无错误分支。
type settleObserver struct {
	total    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func (o *settleObserver) ObserveSettle(outcome string, dur time.Duration) {
	o.total.WithLabelValues(outcome).Inc()
	o.duration.WithLabelValues(outcome).Observe(dur.Seconds())
}

// deliveryObserver 是渠道×结果计数与发送耗时直方图。
// dur<=0 表示未发起发送（skipped 档）：只计数，不产时延样本。
type deliveryObserver struct {
	total    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func (o *deliveryObserver) ObserveDelivery(channel, result string, dur time.Duration) {
	o.total.WithLabelValues(channel, result).Inc()
	if dur > 0 {
		o.duration.WithLabelValues(channel).Observe(dur.Seconds())
	}
}

// rateAdmit 是令牌桶的窄形状（实现为 core/rate.Limiter）。
// 本包与 core/rate 同判据但不 import 具体类型：装饰器只管计数。
type rateAdmit interface {
	Admit(egress string, now time.Time) bool
	RetryAfter(egress string, now time.Time) time.Duration
}

// RateGate 是给 GCRA 限速器加拒绝计数的装饰器。
// 判定原样透传——装饰器不得改变放行结果；结构上满足
// app/worker.RateGate，assembly 用它替换裸限速器喂两个消费面。
type RateGate struct {
	inner   rateAdmit
	rejects *prometheus.CounterVec
}

// WrapRate 包装一个令牌桶。inner 必填：装配缺失是编程错误，
// 宁可构造期 panic 也不放行一个「永不拒绝」的空桶。
func (m *Metrics) WrapRate(inner rateAdmit) *RateGate {
	if inner == nil {
		panic("metrics: WrapRate with nil limiter")
	}
	return &RateGate{inner: inner, rejects: m.rateRejections}
}

// Admit 透传放行判定；拒绝时按出口计数一次。
func (g *RateGate) Admit(egress string, now time.Time) bool {
	if g.inner.Admit(egress, now) {
		return true
	}
	g.rejects.WithLabelValues(egress).Inc()
	return false
}

// RetryAfter 透传等待建议。
func (g *RateGate) RetryAfter(egress string, now time.Time) time.Duration {
	return g.inner.RetryAfter(egress, now)
}

// QueueSource 是积压读数的闭包形状：assembly 包一层
// （pg.ScheduleRepo.QueueCounts + 时钟与业务日换算）后注入。
type QueueSource func(ctx context.Context) (coreschedule.QueueCounts, error)

// queueGauges 是队列水位的四个 gauge 描述符。
// today_final 含 success/failed/skipped 三态行数：终态吞吐与
// 失败面都能从它粗读，细分留给看板 API，不在指标里翻账。
var queueGauges = struct {
	inflight   *prometheus.Desc
	due        *prometheus.Desc
	todayFinal *prometheus.Desc
	retrying   *prometheus.Desc
}{
	inflight: prometheus.NewDesc(namespace+"_queue_inflight",
		"running 且租约未过期的任务行数。", nil, nil),
	due: prometheus.NewDesc(namespace+"_queue_due",
		"pending 且 run_at<=now 的任务行数。", nil, nil),
	todayFinal: prometheus.NewDesc(namespace+"_queue_today_final",
		"当日已落终态（success/failed/skipped）的任务行数。", nil, nil),
	retrying: prometheus.NewDesc(namespace+"_queue_retrying",
		"pending 且 attempts>0 的任务行数。", nil, nil),
}

// queueCollector 实现 prometheus.Collector：每次 scrape 查一次库。
// 取舍：抓取频率是同机 cron 的分钟级，单条只读计数 SQL 远比
// 后台周期刷新简单，也不会引入「指标比队列旧一个周期」的陈旧面。
type queueCollector struct {
	src QueueSource
	log *slog.Logger
}

// RegisterQueue 注册队列积压族。装配期调用一次；重复注册即 panic
// （MustRegister 语义），与其余族的注册面一致。
func (m *Metrics) RegisterQueue(src QueueSource) {
	if src == nil {
		panic("metrics: RegisterQueue with nil source")
	}
	m.registry.MustRegister(&queueCollector{src: src, log: m.log})
}

// Describe 交出四个 gauge 描述符。
func (c *queueCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- queueGauges.inflight
	ch <- queueGauges.due
	ch <- queueGauges.todayFinal
	ch <- queueGauges.retrying
}

// queueQueryTimeout 给单次水位读取设上界：scrape 的 ctx 不会传进
// Collector 接口，这里自带超时，慢库不得拖住整个 /metrics。
const queueQueryTimeout = 5 * time.Second

// Collect 在抓取时刻读一次水位。查询失败只告警并跳过本轮：
// /metrics 必须继续服务其余族，队列面下一轮自愈。
func (c *queueCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), queueQueryTimeout)
	defer cancel()
	counts, err := c.src(ctx)
	if err != nil {
		c.log.Warn("metrics: queue counts failed",
			logfield.KeyEvent, "metrics.queue_counts_failed",
			logfield.KeyError, err.Error())
		return
	}
	ch <- prometheus.MustNewConstMetric(queueGauges.inflight, prometheus.GaugeValue, float64(counts.Inflight))
	ch <- prometheus.MustNewConstMetric(queueGauges.due, prometheus.GaugeValue, float64(counts.Due))
	ch <- prometheus.MustNewConstMetric(queueGauges.todayFinal, prometheus.GaugeValue, float64(counts.TodayFinal))
	ch <- prometheus.MustNewConstMetric(queueGauges.retrying, prometheus.GaugeValue, float64(counts.Retrying))
}
