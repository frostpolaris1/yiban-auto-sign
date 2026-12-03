package assembly

// 访问域装配：学校、学校管理员与两域之间唯一的作用域解析器。
//
// # 功能
// buildAccess 构造学校用例与管理员用例；管理员用例同时充当 authz。
//
// # 归属
// 组合根的访问域，仅 Build 调用。入口层只认一个 Authorizer，
// 故绑定院校的口径只此一份。
//
// # 口径
// 审计可见面与引擎暂停写面都不自建第二套院校判据。

import (
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appschool "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/school"
	appadmin "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schooladmin"
)

// buildAccess 构造学校与管理员用例，并把管理员用例交给 authz。
func (s *buildState) buildAccess() error {
	clk, db, audits := s.clk, s.db, s.audits
	schoolRepo := pg.NewSchoolRepo(db)
	s.schoolRepo = schoolRepo
	schoolSvc, err := appschool.NewService(appschool.Deps{
		Schools: schoolRepo,
		Audit:   audits,
		Tx:      db,
		Clock:   clk,
	})
	if err != nil {
		return fmt.Errorf("assembly: school service: %w", err)
	}
	s.schoolSvc = schoolSvc
	// adminSvc 同时是三个域的作用域解析器：
	// 入口层只认一个 Authorizer，故绑定校口径只有一份。
	// 审计可见面与引擎暂停写面都不自建第二套院校判据。
	adminSvc, err := appadmin.NewService(appadmin.Deps{
		Admins:  pg.NewAdminSchoolRepo(db),
		Users:   pg.NewUserRepo(db),
		Schools: schoolRepo,
		Audit:   audits,
		Tx:      db,
		Clock:   clk,
	})
	if err != nil {
		return fmt.Errorf("assembly: admin service: %w", err)
	}
	s.adminSvc = adminSvc
	s.authz = adminSvc
	return nil
}
