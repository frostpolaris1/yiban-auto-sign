// 注册域名限流：同一邮箱域在滑动窗口内的成功注册上限。
//
// # 功能
// emailDomainRegisterThrottle 按归一域名记「已占坑的注册」，窗口内到顶
// 即拒绝后续注册；本文件的 typed 错误供入口层写 Retry-After。
// 域名黑白名单本身是 core/user 的纯函数，不在此重复。
//
// # 归属
// app 层用例状态，随 Service 构造。入口层只认 typed 错误的 RetryAfter。
//
// # 口径
// 只计**成功**注册：reserve 在建号前占坑，任何失败路径 release 撤销，
// 并发下窗口计数不超上限（占坑与判限同锁，仿 reauthThrottle）。
// 单进程内存态：多副本各自计，窗口封顶单副本的灌号速率。
// 表规模有界（maxDomainThrottleEntries），到顶先清过期、仍满删最旧。
// 限流命中回 rate_limited（HTTP 429），文案不回显域名与窗口参数。

package auth

import (
	"sync"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
)

// defaultEmailDomainRegisterWindow 是上限>0 但未给窗口时的缺省回落值。
const defaultEmailDomainRegisterWindow = 10 * time.Minute

// ErrEmailDomainThrottledMessage 是域限流命中的稳定文案。
// 不回显域名与阈值：限流参数属运维面，公开回包不给探测面。
const ErrEmailDomainThrottledMessage = "too many registrations from this email domain"

// EmailDomainThrottled 是邮箱域注册限流命中的 typed 错误。
// 包装 rate_limited 稳定错误（Unwrap 供 errs.From 按码映射 429）；
// RetryAfter 是建议重试时长，入口层据此写 Retry-After 头。
type EmailDomainThrottled struct {
	err        *errs.Error
	RetryAfter time.Duration
}

// NewEmailDomainThrottled 构造节流错误：稳定码 rate_limited 加建议重试时长。
func NewEmailDomainThrottled(retryAfter time.Duration) *EmailDomainThrottled {
	return &EmailDomainThrottled{
		err:        errs.New(errs.CodeRateLimited, ErrEmailDomainThrottledMessage),
		RetryAfter: retryAfter,
	}
}

// Error 实现 error。
func (e *EmailDomainThrottled) Error() string { return e.err.Error() }

// Unwrap 暴露稳定错误：respond 按 rate_limited 码回 429。
func (e *EmailDomainThrottled) Unwrap() error { return e.err }

// maxDomainThrottleEntries 是域名节流表的内存上限。
// 域名来自请求体，公开端点可被大量不同域名灌入；到顶先清窗口外条目，
// 仍满则删最早条目（放过一次多余注册，换内存有界）。
const maxDomainThrottleEntries = 4096

// emailDomainRegisterThrottle 是按归一域名的滑动窗口计数。并发安全。
type emailDomainRegisterThrottle struct {
	mu     sync.Mutex
	marks  map[string][]time.Time
	clock  clock.Clock
	limit  int
	window time.Duration
}

// newEmailDomainRegisterThrottle 构造节流表。limit<=0 返回 nil（关闭）。
// window<=0 且 limit>0 时用缺省窗口，不信任调用方给的零值。
func newEmailDomainRegisterThrottle(clk clock.Clock, limit int, window time.Duration) *emailDomainRegisterThrottle {
	if limit <= 0 {
		return nil
	}
	if window <= 0 {
		window = defaultEmailDomainRegisterWindow
	}
	return &emailDomainRegisterThrottle{
		marks:  map[string][]time.Time{},
		clock:  clk,
		limit:  limit,
		window: window,
	}
}

// reserve 原子占坑：清窗、判限与递增在同一把锁内完成。
// ok=false 表示窗口内已达上限，wait 为最早坑位离开窗口的剩余时长。
func (t *emailDomainRegisterThrottle) reserve(domain string) (wait time.Duration, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock.Now().UTC()
	at := t.marks[domain]
	kept := at[:0]
	for _, ts := range at {
		if now.Sub(ts) < t.window {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(t.marks, domain)
	} else {
		t.marks[domain] = kept
	}
	if len(kept) >= t.limit {
		wait = t.window - now.Sub(kept[0])
		if wait < 0 {
			wait = 0
		}
		return wait, false
	}
	if _, existed := t.marks[domain]; !existed && len(t.marks) >= maxDomainThrottleEntries {
		t.evict(now)
	}
	t.marks[domain] = append(t.marks[domain], now)
	return 0, true
}

// release 撤销一次占坑。占坑后的失败不是成功注册，不得计入。
func (t *emailDomainRegisterThrottle) release(domain string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	at, ok := t.marks[domain]
	if !ok || len(at) == 0 {
		return
	}
	at = at[:len(at)-1]
	if len(at) == 0 {
		delete(t.marks, domain)
		return
	}
	t.marks[domain] = at
}

// evict 清窗口外条目；仍满则删「最早首坑」的域名。调用方须持锁。
func (t *emailDomainRegisterThrottle) evict(now time.Time) {
	for domain, at := range t.marks {
		kept := at[:0]
		for _, ts := range at {
			if now.Sub(ts) < t.window {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			delete(t.marks, domain)
		} else {
			t.marks[domain] = kept
		}
	}
	if len(t.marks) < maxDomainThrottleEntries {
		return
	}
	var oldestDomain string
	var oldest time.Time
	for domain, at := range t.marks {
		if at[0].Before(oldest) || oldestDomain == "" {
			oldestDomain, oldest = domain, at[0]
		}
	}
	delete(t.marks, oldestDomain)
}
