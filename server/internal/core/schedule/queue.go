package schedule

// /metrics 队列积压的计数形状（批 rel-b2）。
//
// # 功能
// 定义运维观测面的四个队列水位：在飞、到期、当日终态、待重试。
// 只有计数：不携带行、不携带手机号，可与监控快照完全分离地供给
// /metrics 抓取。只读形状，本文件没有任何写路径。
//
// # 归属
// core/schedule 纯领域包。端口形状放 core 与快照先例一致
// （EngineData 同款）：实现为 pg.ScheduleRepo.QueueCounts，
// 消费者是 adapters/metrics 的抓取期 Collector，经 assembly 闭包注入。
//
// # 口径
// 按 sign_tasks **行**计数，不做账号去重——KPI 面的「每账号最后一条」
// 是看板口径，积压水位要的是行数。Inflight/Due/Retrying 只统计
// day>=今天 的行（跨日行不混算，与 EngineSnapshot 同判据）；
// TodayFinal 统计 day=今天 的 success/failed/skipped 行数。

// QueueCounts 是一次抓取周期的队列水位读数。
type QueueCounts struct {
	// Inflight 是 running 且租约未过期的行数。
	Inflight int64
	// Due 是 pending 且 run_at<=now 的行数（到点未执行）。
	Due int64
	// TodayFinal 是当日已落终态（success/failed/skipped）的行数。
	TodayFinal int64
	// Retrying 是 pending 且 attempts>0 的行数（业务尝试后的退避面）。
	Retrying int64
}
