package ratelimit

// 滑动窗口计数限流器。
//
// # 功能
// 按字符串键统计窗口内的放行次数：窗口内达到 limit 即拒绝，
// 并给出最早一次放行离开窗口的剩余时长。本文件**不**读请求体、
// **不**写响应。
//
// # 归属
// entry/http 传输层。注册每 IP 桶等「N 次 / W 分钟」口径的入站闸使用它；
// 令牌桶 Throttle 的线性补充语义与这种口径不同，故单列。
//
// # 口径
// 窗口内额度不随时间线性恢复：整窗滑过才释放（与域名注册窗口同口径）。
// 时间由注入的时钟给出（缺省 time.Now），测试可替换 now 验证窗口过期。
// 表规模有界（defaultMaxKeys）：到顶先清过期条目，仍满删最早首坑的键。
// nil 实例视为不限流：与 Throttle.Allow 的 nil 语义一致。

import (
	"fmt"
	"sync"
	"time"
)

// WindowThrottle 是按字符串键的滑动窗口计数。并发安全。
// 零值不可用；请用 NewWindowThrottle 构造。
type WindowThrottle struct {
	mu     sync.Mutex
	marks  map[string][]time.Time
	now    func() time.Time
	limit  int
	window time.Duration
}

// NewWindowThrottle 构造滑动窗口限流器。limit 与 window 都必须为正：
// 零值或负值是配置错误，失败关闭优先于静默全放行。
func NewWindowThrottle(limit int, window time.Duration) (*WindowThrottle, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("ratelimit: window limit must be positive, got %d", limit)
	}
	if window <= 0 {
		return nil, fmt.Errorf("ratelimit: window duration must be positive, got %s", window)
	}
	return &WindowThrottle{
		marks:  map[string][]time.Time{},
		now:    time.Now,
		limit:  limit,
		window: window,
	}, nil
}

// Allow 报告 key 在窗口内是否可放行；拒绝时给出建议等待。
// nil 接收者视为不限流。
func (t *WindowThrottle) Allow(key string) (bool, time.Duration) {
	if t == nil {
		return true, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now().UTC()
	at := t.marks[key]
	kept := at[:0]
	for _, ts := range at {
		if now.Sub(ts) < t.window {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(t.marks, key)
	} else {
		t.marks[key] = kept
	}
	if len(kept) >= t.limit {
		wait := t.window - now.Sub(kept[0])
		if wait < 0 {
			wait = 0
		}
		return false, wait
	}
	if _, existed := t.marks[key]; !existed && len(t.marks) >= defaultMaxKeys {
		t.evictLocked(now)
	}
	t.marks[key] = append(t.marks[key], now)
	return true, 0
}

// evictLocked 清窗口外条目；仍满则删最早首坑的键。调用方持锁。
func (t *WindowThrottle) evictLocked(now time.Time) {
	for key, at := range t.marks {
		kept := at[:0]
		for _, ts := range at {
			if now.Sub(ts) < t.window {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			delete(t.marks, key)
		} else {
			t.marks[key] = kept
		}
	}
	if len(t.marks) < defaultMaxKeys {
		return
	}
	var oldestKey string
	var oldest time.Time
	for key, at := range t.marks {
		if oldestKey == "" || at[0].Before(oldest) {
			oldestKey, oldest = key, at[0]
		}
	}
	delete(t.marks, oldestKey)
}
