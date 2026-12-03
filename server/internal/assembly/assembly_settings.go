package assembly

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	anchoradapter "github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/anchor"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/config"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	appaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/account"
	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appnotify "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/notify"
	appschedule "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/schedule"
	appsettings "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/settings"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	coremail "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/mail"
	corewebhook "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/webhook"
	audithttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/audit"
	notifyhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/notify"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/router"
	systemhttp "github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/system"
)

// 设置覆盖链与设置面装配（sett2 / 3b / 3c / r4r）。
//
// # 功能
// 覆盖链解析器、名册条目、可写回键的读取与日切构建读数；
// buildSettings 装配通知订阅、站内信、公告、设置名册与审计只读列表。
//
// # 归属
// 组合根的设置域；env 兜底视图由 config.Load 的定型值派生，
// 不另读进程环境。
//
// # 口径
// 名册随二进制嵌入，缺域即启动失败；配额两键 DB-only，缺行=1。

// buildSettings 装配通知订阅、站内信、公告、设置名册与审计只读列表。
//
// 名册随二进制嵌入（internal/configdata），不存在“文件缺失”的降级路径：
// 嵌入名册损坏是构建缺陷，一律失败关闭。带病的名册会把错误的信息
// 展示成配置事实。
func buildSettings(db *pg.DB, audits *pg.AuditRepo, clk clock.Clock,
	logger *slog.Logger, mailer coremail.Sender, cooldown appsettings.Cooldown,
	webhook corewebhook.Sender, webhookCooldown appsettings.Cooldown,
	autoApprove appsettings.AutoApproveStore, settingsRepo *pg.SettingsRepo,
	settingsResolver *appsettings.Resolver, scheduleEnv appsettings.ScheduleEnv, mailResolver *appsettings.MailResolver,
	cipher *appaccount.Cipher, auditAnchorFile string,
	authz router.Authorizer) (*notifyhttp.Handler, *systemhttp.Handler, *audithttp.Handler, *appsettings.Service, error) {
	notifySvc, err := appnotify.NewService(pg.NewNotificationPrefsRepo(db))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: notify service: %w", err)
	}
	inboxSvc, err := appnotify.NewInbox(appnotify.InboxDeps{
		Repo:  pg.NewNotificationRepo(db),
		Clock: clk,
	})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: notification inbox: %w", err)
	}
	announcementSvc, err := appsettings.NewService(appsettings.Deps{
		Store:           pg.NewAnnouncementRepo(db),
		Audit:           audits,
		Tx:              db,
		Clock:           clk,
		Mail:            mailer,
		Webhook:         webhook,
		Cooldown:        cooldown,
		WebhookCooldown: webhookCooldown,
		AutoApprove:     autoApprove,
		Schedule:        settingsRepo,
		Resolver:        settingsResolver,
		ScheduleEnv:     scheduleEnv,
		Cipher:          cipher,
		MailResolver:    mailResolver,
		Logger:          logger,
	})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: announcement service: %w", err)
	}
	reader, err := appaudit.NewReader(audits)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: audit reader: %w", err)
	}
	// 巡检复用同一个 AuditRepo：适配器持有 HMAC 密钥，用例只拿结论。
	inspector, err := appaudit.NewInspector(audits, clk)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: audit inspector: %w", err)
	}
	// 导出复用同一个 reader：过滤与脱敏口径与列表只有一套。
	exporter, err := appaudit.NewExporter(reader, audits, db, clk)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: audit exporter: %w", err)
	}
	// 库外锚点：路径为空表示未配置，巡检端点不做比对（现行为）。
	if auditAnchorFile != "" {
		inspector.WithAnchor(anchoradapter.NewFile(auditAnchorFile)).WithAnchorMeta(audits)
	}

	entries, err := config.Registry()
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: configuration registry: %w", err)
	}
	roster, err := appsettings.NewRoster(rosterEntries(entries), config.Env{})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("assembly: configuration roster: %w", err)
	}
	// sett2：名册接覆盖链，写回键在 DB 行存在时报 source=db。
	roster.WithOverrides(settingsResolver)
	notifyHandler := notifyhttp.NewHandler(notifySvc).WithInbox(inboxSvc)
	systemHandler := systemhttp.NewHandler(roster, announcementSvc, announcementSvc).
		WithAutoApprove(announcementSvc).
		WithWebhookTest(announcementSvc).
		WithScheduleSettings(announcementSvc).
		WithQuotaSettings(announcementSvc).
		WithMailSettings(announcementSvc)
	return notifyHandler, systemHandler,
		audithttp.NewHandler(reader, authz).WithStatus(inspector).WithExport(exporter, clk),
		announcementSvc, nil
}

// rosterEntries 把适配器的名册条目转成用例视图。
// 只放行 scope=server：设置页展示的是服务进程的配置面；
// scope=cli 的键（backup 口令、迁移旧钥、bench DSN）不属于它，
// 列出来等于把运维工具的密钥位暴露给管理员界面。
func rosterEntries(entries []config.RegistryEntry) []appsettings.Entry {
	out := make([]appsettings.Entry, 0, len(entries))
	for _, entry := range entries {
		if entry.Scope != config.ScopeServer {
			continue
		}
		out = append(out, appsettings.Entry{
			Key:        entry.Key,
			Group:      entry.Group,
			Sensitive:  entry.Sensitive,
			Default:    entry.Default,
			HasDefault: entry.HasDefault,
		})
	}
	return out
}

// buildSettingsResolver 构造覆盖链解析器（sett2 起、r4r 扩配额两键）。
// 整型域取自嵌入名册 domain（唯一源）：两枚 edge 键缺域即启动失败，
// 写面不得猜域。布尔键无域，只认真小写 true/false 字面。
// 配额两键是 DB-only：不经名册，域由 app/settings 的 QuotaMin/QuotaMax 单源持有。
func buildSettingsResolver(store appsettings.ScheduleStore,
	entries []config.RegistryEntry, logger *slog.Logger) (*appsettings.Resolver, error) {
	// 名册键→行键的映射单源在 app/settings（RegistryKeyAliases）；
	// 这里只把名册 domain 注入到正确的行键上。
	aliases := appsettings.RegistryKeyAliases()
	byKey := make(map[string]config.RegistryEntry, len(entries))
	for _, entry := range entries {
		byKey[entry.Key] = entry
	}
	domains := make(map[string]appsettings.SettingDomain, 2)
	for registryKey, settingsKey := range aliases {
		entry, ok := byKey[registryKey]
		if !ok || entry.Scope != config.ScopeServer {
			return nil, fmt.Errorf("assembly: writable key %s is not a server registry entry", registryKey)
		}
		if settingsKey == appsettings.KeyScheduleAllowTimePref {
			continue // 布尔键无域：字面判定在读取端口内
		}
		if len(entry.Domain) != 2 {
			return nil, fmt.Errorf("assembly: writable key %s has no registry domain", registryKey)
		}
		domains[settingsKey] = appsettings.SettingDomain{
			Min: int(entry.Domain[0]), Max: int(entry.Domain[1]),
		}
	}
	resolver, err := appsettings.NewResolver(store, domains, logger)
	if err != nil {
		return nil, fmt.Errorf("assembly: settings resolver: %w", err)
	}
	return resolver, nil
}

// mailEnvFromConfig 把 config.Load 的定型值转成 mail 六键的 env/registry 兜底视图。
// 来源按「env 是否显式给非空值」判定，与名册口径一致：
// 非空 env=env，否则 default（值仍取 cfg 的定型值，即 registry 缺省）。
// 本函数不读进程环境以外的任何来源；src 由调用方注入（生产是 config.Env）。
func mailEnvFromConfig(cfg *config.Config, src config.Source) appsettings.MailEnv {
	value := func(key, effective string) appsettings.MailEnvValue {
		if raw, ok := src.Lookup(key); ok && raw != "" {
			return appsettings.MailEnvValue{Value: effective, Source: appsettings.MailSourceEnv}
		}
		return appsettings.MailEnvValue{Value: effective, Source: appsettings.MailSourceDefault}
	}
	return appsettings.MailEnv{
		Host:    value("YIBAN_MAIL_SMTP_HOST", cfg.MailHost),
		Port:    value("YIBAN_MAIL_SMTP_PORT", strconv.Itoa(cfg.MailPort)),
		TLSMode: value("YIBAN_MAIL_TLS_MODE", cfg.MailTLSMode),
		From:    value("YIBAN_MAIL_FROM", cfg.MailFrom),
		User:    value("YIBAN_MAIL_USER", cfg.MailUser),
		Pass:    value("YIBAN_MAIL_PASS", cfg.MailPass),
	}
}

// scheduleEnvFromConfig 把 config.Load 的定型值转成名册 3 枚可写调度键的 env/default 兜底视图。
func scheduleEnvFromConfig(cfg *config.Config, src config.Source) appsettings.ScheduleEnv {
	sourceOf := func(key string) appsettings.ScheduleSource {
		if raw, ok := src.Lookup(key); ok && raw != "" {
			return appsettings.ScheduleSourceEnv
		}
		return appsettings.ScheduleSourceDefault
	}
	return appsettings.ScheduleEnv{
		EdgeFrontSec: appsettings.ScheduleEnvInt{
			Value:  int(cfg.EdgeFront / time.Second),
			Source: sourceOf("YIBAN_WINDOW_EDGE_FRONT_SEC"),
		},
		EdgeBackSec: appsettings.ScheduleEnvInt{
			Value:  int(cfg.EdgeBack / time.Second),
			Source: sourceOf("YIBAN_WINDOW_EDGE_BACK_SEC"),
		},
		AllowTimePref: appsettings.ScheduleEnvBool{
			Value:  cfg.AllowTimePref,
			Source: sourceOf("YIBAN_ALLOW_TIME_PREF"),
		},
	}
}

// NewSettingsResolver 构造覆盖链解析器，供 CLI 与装配共用同一构造路径。
// create-master 用它读 quota.max_users（缺行=1）：CLI 与 web 同口径，
// 首装 0 用户建 master 恰好通过，有配额后第二用户拒。
func NewSettingsResolver(store appsettings.ScheduleStore, logger *slog.Logger) (*appsettings.Resolver, error) {
	entries, err := config.Registry()
	if err != nil {
		return nil, fmt.Errorf("assembly: configuration registry: %w", err)
	}
	return buildSettingsResolver(store, entries, logger)
}

// settingsOverrides 把覆盖链解析接到排期消费面（schedulehttp 每请求读）。
type settingsOverrides struct {
	resolver *appsettings.Resolver
	cfg      *config.Config
}

// UsePrefs 解析自选偏好总开关：DB 行存在且合法用行值，否则 env 值。
func (o settingsOverrides) UsePrefs(ctx context.Context) (bool, error) {
	return o.resolver.ResolveBool(ctx, appsettings.KeyScheduleAllowTimePref, o.cfg.AllowTimePref)
}

// Edges 解析窗口两端裁剪秒：DB 行存在且在域内用行值，否则 env 值。
func (o settingsOverrides) Edges(ctx context.Context) (time.Duration, time.Duration, error) {
	front, err := o.resolver.ResolveInt(ctx, appsettings.KeyScheduleEdgeFrontSec, int(o.cfg.EdgeFront/time.Second))
	if err != nil {
		return 0, 0, err
	}
	back, err := o.resolver.ResolveInt(ctx, appsettings.KeyScheduleEdgeBackSec, int(o.cfg.EdgeBack/time.Second))
	if err != nil {
		return 0, 0, err
	}
	return time.Duration(front) * time.Second, time.Duration(back) * time.Second, nil
}

// SignDist 解析铺点分布档：DB 行存在且在词表内用行值，否则缺省 front。
// 与日切构建同一解析口径（buildScheduleOverrides 复用同一映射）。
func (o settingsOverrides) SignDist(ctx context.Context) (appschedule.SignDist, error) {
	value, err := o.resolver.ResolveSignDist(ctx, appsettings.SignDistFront)
	if err != nil {
		return appschedule.SignDistFront, err
	}
	return scheduleSignDistOf(value), nil
}

// WeekendSign 解析某业务日是否允许铺行：周六/周日读对应 DB-only 键，
// 缺行=false（对齐日切构建）；非周末恒真且不读库。
func (o settingsOverrides) WeekendSign(ctx context.Context, day time.Time) (bool, error) {
	switch day.Weekday() {
	case time.Sunday:
		return o.resolver.ResolveBool(ctx, appsettings.KeyScheduleSundaySign, false)
	case time.Saturday:
		return o.resolver.ResolveBool(ctx, appsettings.KeyScheduleSaturdaySign, false)
	default:
		return true, nil
	}
}

// buildScheduleOverrides 组装日切构建的可写回键读数。
// 口径：当日已铺行不回改——改值自下一次构建（次日凌晨 00:10）生效。
// 批 3b 扩周末门两键：DB-only 键无 env 对应位，缺行=false=不签
// （ResolveBool 的 envValue 固定传 false，即键的缺行语义）。
// 批 3c 扩分布档：缺行=SignDistFront（现行默认档，既有 Front=true 同形）。
func buildScheduleOverrides(ctx context.Context, resolver *appsettings.Resolver, cfg *config.Config) (appschedule.BuildOverrides, error) {
	usePrefs, err := resolver.ResolveBool(ctx, appsettings.KeyScheduleAllowTimePref, cfg.AllowTimePref)
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	front, err := resolver.ResolveInt(ctx, appsettings.KeyScheduleEdgeFrontSec, int(cfg.EdgeFront/time.Second))
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	back, err := resolver.ResolveInt(ctx, appsettings.KeyScheduleEdgeBackSec, int(cfg.EdgeBack/time.Second))
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	sundaySign, err := resolver.ResolveBool(ctx, appsettings.KeyScheduleSundaySign, false)
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	saturdaySign, err := resolver.ResolveBool(ctx, appsettings.KeyScheduleSaturdaySign, false)
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	signDist, err := resolver.ResolveSignDist(ctx, appsettings.SignDistFront)
	if err != nil {
		return appschedule.BuildOverrides{}, err
	}
	return appschedule.BuildOverrides{
		UsePrefs:     usePrefs,
		EdgeFront:    time.Duration(front) * time.Second,
		EdgeBack:     time.Duration(back) * time.Second,
		SundaySign:   sundaySign,
		SaturdaySign: saturdaySign,
		SignDist:     scheduleSignDistOf(signDist),
	}, nil
}

// scheduleSignDistOf 把 settings 的字符串枚举映射成计划用例的档位枚举。
// 映射只此一处（app 目录之间不互相 import）：词表单源在 app/settings，
// 计划用例只认自己的枚举。未知值按默认档 front 处理（读面已保证词表内，
// 这里 fail-safe）。
func scheduleSignDistOf(value appsettings.SignDist) appschedule.SignDist {
	if value == appsettings.SignDistUniform {
		return appschedule.SignDistUniform
	}
	return appschedule.SignDistFront
}

// buildSettingsSurface 装配通知订阅、站内信、公告、设置名册与审计只读列表。
// 外呼端口与测试冷却都已在基础设施阶段就位。
func (s *buildState) buildSettingsSurface() error {
	cfg := s.cfg
	notifyLib, systemLib, auditLib, settingsSvc, err := buildSettings(s.db, s.audits, s.clk, s.logger,
		s.mailer, s.mailTestThrottle, s.webhookSender, s.webhookTestThrottle,
		s.settingsRepo, s.settingsRepo, s.settingsResolver,
		scheduleEnvFromConfig(cfg, config.Env{}), s.mailResolver, s.cipher, cfg.AuditAnchorFile, s.authz)
	if err != nil {
		return err
	}
	s.notifyLib, s.systemLib, s.auditLib, s.settingsSvc = notifyLib, systemLib, auditLib, settingsSvc
	return nil
}
