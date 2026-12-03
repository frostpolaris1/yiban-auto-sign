package assembly

// 定位策略域装配。
//
// # 功能
// buildLocation 构造账号定位策略用例；worker 的定位端口与入口处理器共用同一实例。
//
// # 归属
// 组合根的定位域，仅 Build 调用。
//
// # 口径
// 位置数据只经由账号用例读写；本域不另持判据。

import (
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	applocation "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/location"
)

// buildLocation 构造账号定位策略用例。
func (s *buildState) buildLocation() error {
	db, audits, clk := s.db, s.audits, s.clk
	accountSvc := s.accountSvc
	locationSvc, err := applocation.NewService(applocation.Deps{
		Store:    pg.NewLocationRepo(db),
		Accounts: accountSvc,
		Audit:    audits,
		Tx:       db,
		Clock:    clk,
	})
	if err != nil {
		return fmt.Errorf("assembly: location service: %w", err)
	}
	s.locationSvc = locationSvc
	return nil
}
