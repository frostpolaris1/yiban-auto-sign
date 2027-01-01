package assembly

import (
	"context"
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/user"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

// 账号域的组合根适配：设备读回。
//
// # 功能
// accountDeviceReader 把 provider 设备读回适配成账号用例的设备端口。
//
// # 归属
// 组合根适配，只此一处：app/account 不依赖 signing 类型；
// adapters 不得 import providers，故实现在组合根。
//
// # 口径
// 明文凭据只进 provider；返回值不含凭据，错误原样上抛由用例分类。

// accountDeviceReader 把 provider 的设备读回适配成账号用例的设备端口。
//
// 组合根适配：只做 provider 设备读回 → app/account 端口的形状转换。
// 适配只在此一处（同 workerCredentials 口径）：app/account 不依赖
// signing 类型；adapters 不得 import providers，故实现在组合根。
// provider 指针在装配时注入；六个请求链的会话缓存由 provider 自持。
// 注入的是交互面 gated provider：设备读回与认证同过急停/出口闸。
type accountDeviceReader struct {
	provider deviceStateReader
}

var _ appaccount.DeviceReader = accountDeviceReader{}

// DeviceState 读一次平台登记的设备字段。
// 明文凭据只进 provider；返回值不含凭据，错误原样上抛由用例分类。
func (r accountDeviceReader) DeviceState(ctx context.Context, accountID string, cred appaccount.SigningCredential) (appaccount.DeviceState, error) {
	state, err := r.provider.DeviceStateOf(ctx, accountID, contract.Credential{
		Phone:      cred.Phone,
		Password:   cred.Password,
		DeviceCode: cred.DeviceCode,
		PhoneModel: cred.PhoneModel,
	})
	if err != nil {
		return appaccount.DeviceState{}, err
	}
	return appaccount.DeviceState{
		Authorized: state.Authorized,
		Code:       state.Code,
		PhoneModel: state.PhoneModel,
	}, nil
}

// buildAccount 构造账号用例；设备读回与认证共用同一 gated provider。
// 用户仓储在此定型：账号用例的属主活跃校验与用户用例共用同一实例。
func (s *buildState) buildAccount() error {
	logger, clk, db, audits := s.logger, s.clk, s.db, s.audits
	gated := s.gated
	schoolRepo, schoolSvc := s.schoolRepo, s.schoolSvc
	settingsRepo, settingsResolver := s.settingsRepo, s.settingsResolver
	cipher, notificationDispatcher := s.cipher, s.notificationDispatcher
	// 用户仓储先于账号服务构造：账号用例的属主活跃校验复用同一实例
	//（仓储无状态）。Sessions 是会话撤销原语：重置口令与软删后立即
	// 失效全部会话。OwnerAccounts 用同一份用户仓储：名下账号计数是
	// 它的一条只读 SQL。
	userRepo := pg.NewUserRepo(db)
	s.userRepo = userRepo
	accountSvc, err := appaccount.NewService(appaccount.Deps{
		Accounts:         pg.NewAccountRepo(db),
		Schools:          schoolRepo,
		Audit:            audits,
		Tx:               db,
		Clock:            clk,
		Cipher:           cipher,
		Owner:            userRepo,
		Device:           accountDeviceReader{provider: gated},
		Settings:         settingsRepo,
		Identity:         gated,
		SchoolProjection: schoolSvc,
		Quota:            settingsResolver,
		ReviewAlerts:     notificationDispatcher,
		Logger:           logger,
	})
	if err != nil {
		return fmt.Errorf("assembly: account service: %w", err)
	}
	s.accountSvc = accountSvc
	// 关闭顺序：先取消并等待在飞自动核验，再关池。
	s.pushClose(func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
		accountSvc.Shutdown(ctx)
		cancel()
	})
	return nil
}

// buildUser 构造用户用例；KDF 闸与认证用例共用同一进程级实例。
func (s *buildState) buildUser() error {
	userRepo, audits, clk := s.userRepo, s.audits, s.clk
	db := s.db
	settingsResolver, issuer, kdf := s.settingsResolver, s.issuer, s.kdf
	userSvc, err := appuser.NewService(appuser.Deps{
		Users:         userRepo,
		Audit:         audits,
		Tx:            db,
		Clock:         clk,
		KDF:           kdf,
		Quota:         settingsResolver,
		Sessions:      issuer,
		OwnerAccounts: userRepo,
		Resets:        pg.NewPasswordResetRepo(db),
	})
	if err != nil {
		return fmt.Errorf("assembly: user service: %w", err)
	}
	s.userSvc = userSvc
	return nil
}
