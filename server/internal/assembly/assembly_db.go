package assembly

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
)

// 数据库启动链：单实例锁、迁移预算与连接池预算。
//
// # 功能
// 启动锁先于一切 schema 写入；迁移与应用分预算，
// 建池与启动时孤儿回收各用独立预算，互不牵连。
// 锁连接失效即 fail-stop：无法证明单实例就不继续服务。
//
// # 归属
// 组合根的数据库启动面，仅 Build 调用；
// 失效退出经 startupLockFailStop 接缝，测试可替换观察。
//
// # 口径
// 锁用裸 DSN 的独立长连持有，不占连接池；
// 被拒实例不得先跑迁移。

// startupLockHandle 是 Build 依赖的启动锁面：关机释放与失效通知。
// 接缝让测试注入失效事件，不必真断一条数据库连接。
type startupLockHandle interface {
	Close()
	Lost() <-chan error
}

// acquireStartupLock 是启动锁获取接缝。生产接真 pg 实现。
var acquireStartupLock = func(ctx context.Context, dsn string) (startupLockHandle, error) {
	return pg.AcquireStartupLock(ctx, pg.StartupLockOptions{DSN: dsn})
}

// startupLockFailStop 是锁连接失效后的进程退出。
// 测试替换它观察调用；生产必须真退出，不能带着失效的锁继续服务。
var startupLockFailStop = func() { os.Exit(1) }

// watchStartupLock 在持锁连接失效时记 ERROR 并 fail-stop。
// 探活失败无法证明锁仍属本会话，继续运行会与第二实例并存。
func watchStartupLock(lock startupLockHandle, logger *slog.Logger) {
	go func() {
		err, ok := <-lock.Lost()
		if !ok {
			return
		}
		logger.Error("startup lock connection lost; exiting without graceful shutdown",
			logfield.KeyEvent, "assembly.startup_lock_lost",
			logfield.KeyError, err.Error())
		startupLockFailStop()
	}()
}

// startupMigrateBudget 是启动时应用迁移的总预算（P0-3）。
// 00032 起迁移里有 CREATE INDEX CONCURRENTLY：大表建索引可能远超 30s，
// 旧预算会取消 CIC、留下 INVALID 索引，systemd 重启环里反复失败。
// 大表迁移仍应优先在停服窗口跑 yiban-cli migrate / update.sh（5 分钟预算），
// 启动自愈只兜小步迁移；失败信息指向 deploy/README.md §7.1。
const startupMigrateBudget = 10 * time.Minute

// startupOpenBudget 只覆盖启动锁建连、迁移之后的建池与 Ping，不与迁移共享预算。
// 迁移合法地接近 10 分钟时，若复用同一 ctx，Ping 会以 deadline exceeded
// 失败，表现为“迁移成功但服务起不来”；开池是短动作，单独 30s 即可。
const startupOpenBudget = 30 * time.Second

// startupRecoverBudget 只覆盖启动时的孤儿任务回收（workerSvc.Recover）。
// Recover 在迁移之后运行；复用迁移 ctx 会在迁移接近预算时把它一起取消，
// 表现为 context.Canceled 导致整进程起不来。独立 30s 足够重置 running 行。
const startupRecoverBudget = 30 * time.Second

// openDatabase 走启动链：单实例锁 → 迁移 → 连接池。
// 锁先挂到关闭链：迁移或建池失败时也释放；建池成功后换成锁+池。
func (s *buildState) openDatabase() error {
	cfg, logger := s.cfg, s.logger
	// 单实例硬门先于一切 schema 写入：被拒实例不得先跑迁移。
	// 锁用裸 DSN 的独立长连持有，不占连接池；连接失效即 fail-stop。
	lockCtx, cancelLock := context.WithTimeout(context.Background(), startupOpenBudget)
	startupLock, err := acquireStartupLock(lockCtx, cfg.DatabaseURL)
	cancelLock()
	if err != nil {
		if errors.Is(err, pg.ErrStartupLockHeld) {
			logger.Error("another server instance is already running; refusing to start",
				logfield.KeyEvent, "assembly.startup_lock_held",
				logfield.KeyError, err.Error())
		}
		return fmt.Errorf("assembly: startup lock: %w", err)
	}
	// 锁独立于连接池：迁移或建池失败时也必须释放，closeFn 先只挂锁。
	s.closeFn = func() { startupLock.Close() }
	watchStartupLock(startupLock, logger)

	migrateCtx, cancelMigrate := context.WithTimeout(context.Background(), startupMigrateBudget)
	defer cancelMigrate()

	if _, err := pg.Migrate(migrateCtx, cfg.DatabaseURL); err != nil {
		// 被取消的 CONCURRENTLY 可能留下 INVALID 索引，恢复步骤在 §7.1。
		return fmt.Errorf("assembly: migrate: %w "+
			"(a cancelled CONCURRENTLY build may leave INVALID indexes; "+
			"see deploy/README.md §7.1)", err)
	}
	cancelMigrate() // 迁移预算到此为止，建池与回收不复用它。
	openCtx, cancelOpen := context.WithTimeout(context.Background(), startupOpenBudget)
	defer cancelOpen()
	db, err := pg.Open(openCtx, pg.Options{DSN: cfg.DatabaseURL})
	if err != nil {
		return fmt.Errorf("assembly: open database: %w", err)
	}
	s.db = db
	s.closeFn = func() {
		startupLock.Close()
		db.Close()
	}
	return nil
}
