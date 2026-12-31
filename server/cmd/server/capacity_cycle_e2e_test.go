package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/schedule"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/school"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/oapi"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// 通过生产装配读取缓存窗口，避免测试手工传入已经校准的调度参数。
func TestCapacityIncludesWorkerPollInterval(t *testing.T) {
	e := newAuthEnvWith(t, func(cfg *config.Config) {
		cfg.Workers = 4
		cfg.AvgAttempt = 3 * time.Second
		cfg.EgressRate = 1
		cfg.Timezone = config.DefaultTimezone
		cfg.EdgeFront, cfg.EdgeBack = time.Minute, time.Minute
	}, nil)
	s05Master(t, e)
	sc, err := pg.NewSchoolRepo(e.db).Create(e.ctx, school.New{Code: "p4-cap", Name: "晨签"})
	if err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScheduleRepo(e.db)
	task, err := repo.CreateSchoolTask(e.ctx, sc.ID, "晨签")
	if err != nil {
		t.Fatal(err)
	}
	loc := p4Location(t)
	day := clock.BusinessDay(clock.System{}.Now(), loc)
	start, end := windowAt(day, loc, [2]int{6, 30}, [2]int{7, 50})
	if _, err := repo.PutWindow(e.ctx, schedule.WindowRecord{SchoolTaskID: task, Day: day, Start: start, End: end, Source: string(contract.WindowPlatform)}, 0); err != nil {
		t.Fatal(err)
	}
	resp, body := e.do("GET", "/api/capacity?school_id="+sc.ID+"&task_id="+task+"&day="+day, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("capacity status = %d", resp.StatusCode)
	}
	var report oapi.CapacityReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatal(err)
	}
	// 4680 秒 × 4 通道 ÷ (3 秒执行 + 2 秒等待) × 0.8，向下取整。
	if report.Capacity != 2995 {
		t.Fatalf("capacity = %d, want 2995", report.Capacity)
	}

	resp, body = e.do("GET", "/api/time-prefs/stats?school_id="+sc.ID+"&task_id="+task, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("stats status = %d", resp.StatusCode)
	}
	var stats oapi.PrefStatsReport
	if err := json.Unmarshal(body, &stats); err != nil {
		t.Fatal(err)
	}
	// 每片按原始吞吐，不再乘全窗口利用系数。
	if len(stats.Slots) == 0 || stats.Slots[0].Cap != 240 {
		t.Fatal("expected 240 attempts per five-minute slot")
	}
}
