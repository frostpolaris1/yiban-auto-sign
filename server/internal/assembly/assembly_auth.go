package assembly

// 认证域装配：会话签发器、KDF 闸、人机验证与认证用例。
//
// # 功能
// buildAuth 装配会话仓储与签发器、进程级 KDF 并发闸、可选的人机验证端口，
// 以及认证用例；系统设置的二次口令窄接口在此接线。
//
// # 归属
// 组合根的认证域，仅 Build 调用；口令重置复用基础阶段的 mail 端口。
//
// # 口径
// 人机验证 off 档不造端口；on 档缺失或无效即启动失败。
// 关闭先等在途投递（有上界），再关池。

import (
	"context"
	"fmt"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/logfield"
	coreuser "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/user"
)

// buildAuth 构造会话与认证用例，并把关闭顺序包在连接池之外。
func (s *buildState) buildAuth() error {
	cfg, logger, clk, db, audits := s.cfg, s.logger, s.clk, s.db, s.audits
	settingsRepo, settingsResolver := s.settingsRepo, s.settingsResolver
	mailer := s.mailer
	sessionRepo := pg.NewSessionRepo(db)
	issuer, err := pg.NewSessionIssuer(sessionRepo, audits, cfg.HashPepper, clk)
	if err != nil {
		return fmt.Errorf("assembly: session issuer: %w", err)
	}
	s.issuer = issuer
	// 一个 KDF 闸服务全部用例：并发上限按进程计，不是按服务计。
	kdf := auth.NewBounded(cfg.KDFConcurrency)
	s.kdf = kdf
	// 人机验证：off 档不造端口，注册行为与未引入时完全一致。
	// log 档造端口但不拦；on 档缺失或无效即拒绝注册。
	var human appauth.HumanVerifier
	humanSiteKey := ""
	if s.humanOn {
		verifier, siteKey, verr := newHumanVerifier(cfg)
		if verr != nil {
			return fmt.Errorf("assembly: turnstile verifier: %w", verr)
		}
		human = verifier
		humanSiteKey = siteKey
		logger.Info("auth: human verification enabled",
			logfield.KeyReason, cfg.TurnstileMode)
	}
	// 注册邮箱域名策略：ALLOWLIST 配了但解析为空 ⇒ 构造失败，装配即报错（fail-closed）。
	emailDomainPolicy, epErr := coreuser.NewEmailDomainPolicy(cfg.EmailDomainAllowlist, cfg.EmailDomainBlocklistExtra)
	if epErr != nil {
		return fmt.Errorf("assembly: email domain policy: %w", epErr)
	}
	authSvc, err := appauth.NewService(appauth.Deps{
		Users:           pg.NewUserRepo(db),
		Sessions:        issuer,
		OtherSessions:   sessionRepo,
		Resets:          pg.NewPasswordResetRepo(db),
		Registrations:   settingsRepo,
		Audits:          audits,
		Tx:              db,
		Clock:           clk,
		Quota:           settingsResolver,
		KDF:             kdf,
		HashPepper:      cfg.HashPepper,
		Mail:            mailer,
		MailBaseURL:     cfg.PublicBaseURL,
		OfficialDomains: cfg.OfficialDomains,
		Human:           human,
		HumanSiteKey:    humanSiteKey,
		HumanEnforce:    cfg.TurnstileMode == config.TurnstileModeOn,
		Logger:          logger,
		// 策略恒注入（内嵌一次性域表始终生效，除非 ALLOWLIST 非空转白名单制）；
		// 上限<=0 时域限流自动关闭。
		EmailDomainPolicy:         emailDomainPolicy,
		EmailDomainRegisterLimit:  cfg.EmailDomainRegisterLimit,
		EmailDomainRegisterWindow: time.Duration(cfg.EmailDomainRegisterWindowSec) * time.Second,
	})
	if err != nil {
		return fmt.Errorf("assembly: auth service: %w", err)
	}
	s.authSvc = authSvc
	// SMTP 设置写面要求二次口令：系统设置处理器与账号/用户/管理员
	// 三个危险操作面共用同一个 authSvc 窄接口（只暴露 Reauthenticate）。
	if s.systemLib != nil {
		s.systemLib.WithReauth(authSvc)
	}
	// 关闭顺序：先等在途投递（有上界），再关池。
	s.pushClose(func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
		_ = authSvc.Close(ctx)
		cancel()
	})
	return nil
}
