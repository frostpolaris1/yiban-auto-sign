package assembly

// 图片库与两类保留期清理。
//
// # 功能
// buildPhotos 构造文件存储与图片用例，并启动图片保留期循环；
// buildRetention 构造过期数据清理用例并启动日循环。
//
// # 归属
// 组合根的图片与保留期域；两个循环都用独立 context，
// 因为 Build 的超时 context 在返回时即取消。
//
// # 口径
// 图片预处理的像素与单边上限是编译期常量；随机裁切只在配置显式开启时生效。

import (
	"context"
	"fmt"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/pg"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/adapters/storage"
	appphotos "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/photos"
	appretention "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/retention"
	coreimage "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/image"
)

// 图片预处理上限：4000 万像素、单边 8192。
// 覆盖主流手机原图；超限在解码前拒绝，避免解压炸弹。
const (
	photoMaxPixels = 40_000_000
	photoMaxSidePx = 8192
)

// buildPhotos 构造图片库并启动图片保留期循环。
func (s *buildState) buildPhotos() error {
	cfg, logger, clk, db, audits := s.cfg, s.logger, s.clk, s.db, s.audits
	accountSvc := s.accountSvc
	// 图片库先于执行循环装配：worker 的选图端口引用同一实例。
	// loc 已在通知投递装配处加载（首个使用者），此处直接复用。
	blobs, err := storage.NewFS(cfg.PhotoDir)
	if err != nil {
		return fmt.Errorf("assembly: photo storage: %w", err)
	}
	// 同一仓储服务图片库与学校默认图：默认图登记在 schools.default_photo_id。
	photoRepo := pg.NewPhotoRepo(db)
	photoSvc, err := appphotos.NewService(appphotos.Deps{
		Store: photoRepo, Blobs: blobs, Clock: clk,
		Audit: audits,
		Tx:    db,
		Options: appphotos.Options{
			MaxPixels: photoMaxPixels, MaxSidePx: photoMaxSidePx,
			// 随机裁切缺省关闭，配置显式开启后才裁。
			Crop: cfg.PhotoCrop,
			// 解码闸按进程计：图片入口只有这一个服务。
			Decode: coreimage.NewGate(coreimage.DecodeConcurrency),
		},
		Accounts:     accountSvc,
		SchoolPhotos: photoRepo,
	})
	if err != nil {
		return fmt.Errorf("assembly: photo service: %w", err)
	}
	// 保留期清理的生产调用者：启动即一轮，之后每 24h 一轮。
	// 用独立 context：Build 的超时 context 在返回时取消，会把循环一起停掉。
	// 关闭路径先停循环再关池；Stack.Close 已包 sync.Once，重复调用安全。
	stopRetention, err := appphotos.StartRetention(context.Background(), photoSvc, logger)
	if err != nil {
		return fmt.Errorf("assembly: retention loop: %w", err)
	}
	s.photoSvc = photoSvc
	// 关闭路径先停循环再关池；Stack.Close 已包 sync.Once，重复调用安全。
	s.pushClose(stopRetention)
	return nil
}

// buildRetention 构造过期数据清理用例并启动日循环。
// 与图片保留期分开：一个是用户策略，一个是表大小。
func (s *buildState) buildRetention() error {
	clk, db, loc, logger := s.clk, s.db, s.loc, s.logger
	// 过期数据清理：会话、重置令牌、90 天前的任务行。
	// 与图片保留期分开：一个是用户策略，一个是表大小。
	retentionSvc, err := appretention.NewService(appretention.Deps{
		Store:    pg.NewMaintenanceRepo(db),
		Clock:    clk,
		Location: loc,
		Logger:   logger,
	})
	if err != nil {
		return fmt.Errorf("assembly: retention service: %w", err)
	}
	stopDataRetention := appretention.Start(context.Background(), retentionSvc, logger)
	s.pushClose(stopDataRetention)
	return nil
}
