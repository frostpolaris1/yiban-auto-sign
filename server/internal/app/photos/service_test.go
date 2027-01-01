package photos_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	appaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/audit"
	appphotos "github.com/frostpolaris1/yiban-auto-sign/server/internal/app/photos"
	coreaccount "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/account"
	coreaudit "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/audit"
	coreauth "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/auth"
	coreclock "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/clock"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/core/errs"
	corephoto "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/photo"
	corescope "github.com/frostpolaris1/yiban-auto-sign/server/internal/core/scope"
)

// ---- 测试替身 ----

type fakeStore struct {
	recs      map[string]corephoto.Record
	byKey     map[string]string
	retention map[string]int
	next      int
	// purgeCalls 记录 PurgeExpired 调用次数：用例必须循环到 0 行。
	purgeCalls int
	// purgeFailures 是前若干次清理的失败次数，用来钉「失败后继续」。
	purgeFailures int
	// purged 在首次真实删行后关闭，供循环用例等待。
	purged chan struct{}
	// refsEntered/refsRelease 让并发用例卡在引用查询里。
	refsEntered chan struct{}
	refsRelease chan struct{}
	// quotaErr 非 nil 时 CreateWithinQuota 直接返回它（配额拒绝用例）。
	quotaErr error
	// quotaSince/quotaLimit 记录最近一次配额参数，供断言。
	quotaSince time.Time
	quotaLimit int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		recs:      map[string]corephoto.Record{},
		byKey:     map[string]string{},
		retention: map[string]int{},
	}
}

func keyOf(rec corephoto.Record) string { return fmt.Sprintf("%s/%x", rec.OwnerUserID, rec.SHA256) }

func (f *fakeStore) Create(_ context.Context, rec corephoto.Record) (corephoto.Record, error) {
	key := keyOf(rec)
	if id, ok := f.byKey[key]; ok {
		existing := f.recs[id]
		if existing.Deleted() {
			existing.DeletedAt = nil
			existing.CreatedAt = rec.CreatedAt
			f.recs[id] = existing
		}
		return existing, nil
	}
	f.next++
	rec.ID = "photo-" + string(rune('0'+f.next))
	f.recs[rec.ID] = rec
	f.byKey[key] = rec.ID
	return rec, nil
}

// CreateWithinQuota 记录窗口参数；quotaErr 非 nil 时模拟配额拒绝，
// 否则转调 Create 保持既有去重行为。
func (f *fakeStore) CreateWithinQuota(ctx context.Context, rec corephoto.Record, since time.Time, limit int) (corephoto.Record, error) {
	f.quotaSince, f.quotaLimit = since, limit
	if f.quotaErr != nil {
		return corephoto.Record{}, f.quotaErr
	}
	return f.Create(ctx, rec)
}

func (f *fakeStore) Get(_ context.Context, scope corescope.Scope, id string) (corephoto.Record, error) {
	if scope.Kind() != corescope.KindUser {
		return corephoto.Record{}, errs.ErrNotFound
	}
	rec, ok := f.recs[id]
	if !ok || rec.Deleted() || rec.OwnerUserID != scope.UserID() {
		return corephoto.Record{}, errs.ErrNotFound
	}
	return rec, nil
}

func (f *fakeStore) List(_ context.Context, scope corescope.Scope, _ string, _ int) ([]corephoto.Record, string, error) {
	if scope.Kind() != corescope.KindUser {
		return nil, "", errs.ErrNotFound
	}
	var out []corephoto.Record
	for _, rec := range f.recs {
		if rec.Deleted() || rec.OwnerUserID != scope.UserID() {
			continue
		}
		out = append(out, rec)
	}
	return out, "", nil
}

func (f *fakeStore) SoftDelete(_ context.Context, scope corescope.Scope, id string, now time.Time) (corephoto.Record, bool, error) {
	if scope.Kind() != corescope.KindUser {
		return corephoto.Record{}, false, errs.ErrNotFound
	}
	rec, ok := f.recs[id]
	if !ok || rec.OwnerUserID != scope.UserID() {
		return corephoto.Record{}, false, errs.ErrNotFound
	}
	if !rec.Deleted() {
		rec.DeletedAt = &now
		f.recs[id] = rec
		return rec, true, nil
	}
	return rec, false, nil
}

func (f *fakeStore) Retention(_ context.Context, userID string) (int, error) {
	return f.retention[userID], nil
}

func (f *fakeStore) PutRetention(_ context.Context, userID string, days int, _ time.Time) error {
	f.retention[userID] = days
	return nil
}

func (f *fakeStore) PurgeExpired(_ context.Context, now time.Time, limit int) (int64, error) {
	f.purgeCalls++
	if f.purgeFailures > 0 {
		f.purgeFailures--
		return 0, errors.New("purge failed")
	}
	var ids []string
	for id, rec := range f.recs {
		days := f.retention[rec.OwnerUserID]
		if days == 0 {
			days = corephoto.DefaultRetentionDays
		}
		if rec.Expired(now, days) {
			ids = append(ids, id)
		}
	}
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	for _, id := range ids {
		delete(f.recs, id)
	}
	if len(ids) > 0 && f.purged != nil {
		select {
		case <-f.purged:
		default:
			close(f.purged)
		}
	}
	return int64(len(ids)), nil
}

// ReferencedDigests 返回全部行（含软删）仍引用的摘要。
// 设置了 refsEntered/refsRelease 时，先在通道上握手，供并发用例制造交错。
func (f *fakeStore) ReferencedDigests(context.Context) (map[[32]byte]struct{}, error) {
	if f.refsEntered != nil {
		close(f.refsEntered)
		<-f.refsRelease
	}
	out := make(map[[32]byte]struct{}, len(f.recs))
	for _, rec := range f.recs {
		out[rec.SHA256] = struct{}{}
	}
	return out, nil
}

// CountLibrary/LibraryAt 实现选图端口：本文件不测选图，
// 这里给最小实现（计数与按偏移取行）保持编译对齐。
func (f *fakeStore) CountLibrary(_ context.Context, ownerUserID string) (int64, error) {
	var n int64
	for _, rec := range f.recs {
		if !rec.Deleted() && rec.OwnerUserID == ownerUserID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) LibraryAt(_ context.Context, ownerUserID string, offset int) (corephoto.Record, error) {
	var out []corephoto.Record
	for _, rec := range f.recs {
		if !rec.Deleted() && rec.OwnerUserID == ownerUserID {
			out = append(out, rec)
		}
	}
	if offset < 0 || offset >= len(out) {
		return corephoto.Record{}, errs.ErrNotFound
	}
	return out[offset], nil
}

type fakeBlobs struct {
	data map[[32]byte][]byte
	// mods 是每份 blob 的修改时间；缺省为 fixedNow。
	mods map[[32]byte]time.Time
	puts int
	fail error
	// removed 记录真实删除顺序，供断言。
	removed [][32]byte
	// removeMiss 模拟「清单里有、删除时已不在」：Remove 返回 false。
	removeMiss bool
	// touchErr 模拟 Touch 失败。
	touchErr error
}

func newFakeBlobs() *fakeBlobs {
	return &fakeBlobs{data: map[[32]byte][]byte{}, mods: map[[32]byte]time.Time{}}
}

func (f *fakeBlobs) Put(_ context.Context, sha [32]byte, data []byte) error {
	f.puts++
	if f.fail != nil {
		return f.fail
	}
	// 与 FS 同形：同一摘要重复写不重写文件，修改时间保持旧值。
	// 刷新只能由 Touch 完成，否则回收竞态用例没有判别力。
	if _, ok := f.data[sha]; ok {
		return nil
	}
	f.data[sha] = append([]byte(nil), data...)
	f.mods[sha] = fixedNow
	return nil
}

func (f *fakeBlobs) Open(_ context.Context, sha [32]byte) (io.ReadCloser, error) {
	data, ok := f.data[sha]
	if !ok {
		return nil, errors.New("blob not found")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeBlobs) List(context.Context) ([]corephoto.Blob, error) {
	out := make([]corephoto.Blob, 0, len(f.data))
	for sha := range f.data {
		mod := f.mods[sha]
		if mod.IsZero() {
			mod = fixedNow
		}
		out = append(out, corephoto.Blob{Digest: sha, ModTime: mod})
	}
	return out, nil
}

func (f *fakeBlobs) Touch(_ context.Context, sha [32]byte, at time.Time) error {
	if f.touchErr != nil {
		return f.touchErr
	}
	if _, ok := f.data[sha]; !ok {
		return errors.New("blob not found")
	}
	f.mods[sha] = at
	return nil
}

func (f *fakeBlobs) Remove(_ context.Context, sha [32]byte) (bool, error) {
	if f.removeMiss {
		return false, nil
	}
	if _, ok := f.data[sha]; !ok {
		return false, nil
	}
	delete(f.data, sha)
	delete(f.mods, sha)
	f.removed = append(f.removed, sha)
	return true, nil
}

// ---- 辅助 ----

var fixedNow = time.Date(2026, 10, 27, 8, 0, 0, 0, time.UTC)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// fakeAudit 捕获审计追加。fail 注入失败，inTx 记录追加时是否在事务内。
type fakeAudit struct {
	entries []coreaudit.Entry
	fail    error
	inTx    []bool
	txDepth int
}

func (f *fakeAudit) Verify(context.Context, int64, int64) (coreaudit.Report, error) {
	return coreaudit.Report{}, nil
}

func (f *fakeAudit) Append(_ context.Context, in coreaudit.Entry) (coreaudit.Row, error) {
	f.entries = append(f.entries, in)
	f.inTx = append(f.inTx, f.txDepth > 0)
	if f.fail != nil {
		return coreaudit.Row{}, f.fail
	}
	return coreaudit.Row{}, nil
}

// fakeTx 直接运行 fn，并让 fakeAudit 感知事务边界。
// fn 出错时回滚 fakeStore 的行快照：对齐真事务的回滚语义。
type fakeTx struct {
	audit *fakeAudit
	store *fakeStore
}

func (f *fakeTx) InTx(_ context.Context, fn func(context.Context) error) error {
	f.audit.txDepth++
	defer func() { f.audit.txDepth-- }()
	snap := make(map[string]corephoto.Record, len(f.store.recs))
	for k, v := range f.store.recs {
		snap[k] = v
	}
	retentionSnap := make(map[string]int, len(f.store.retention))
	for k, v := range f.store.retention {
		retentionSnap[k] = v
	}
	if err := fn(context.Background()); err != nil {
		f.store.recs = snap
		f.store.retention = retentionSnap
		return err
	}
	return nil
}

func newService(t *testing.T, store *fakeStore, blobs *fakeBlobs) (*appphotos.Service, *fakeAudit) {
	t.Helper()
	audits := &fakeAudit{}
	svc, err := appphotos.NewService(appphotos.Deps{
		Store: store, Blobs: blobs, Audit: audits, Tx: &fakeTx{audit: audits, store: store},
		Clock:        coreclock.Fixed{T: fixedNow},
		Options:      appphotos.Options{MaxPixels: 4_000_000, MaxSidePx: 4096},
		Accounts:     stubAccounts{},
		SchoolPhotos: stubSchoolPhotos{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, audits
}

// stubAccounts 与 stubSchoolPhotos 只为满足依赖判据：
// 本文件不测按账号列照片与学校默认图（真库 e2e 覆盖）。
type stubAccounts struct{}

func (stubAccounts) Get(context.Context, corescope.Scope, string) (coreaccount.Record, error) {
	return coreaccount.Record{}, errs.ErrNotFound
}

type stubSchoolPhotos struct{}

func (stubSchoolPhotos) SchoolWritable(context.Context, corescope.Scope, string) error {
	return errs.ErrNotFound
}

func (stubSchoolPhotos) PhotoForDefault(context.Context, corescope.Scope, string, string) (corephoto.Record, error) {
	return corephoto.Record{}, errs.ErrNotFound
}

func (stubSchoolPhotos) RegisterSchoolOwned(context.Context, string, corephoto.Record) (corephoto.Record, error) {
	return corephoto.Record{}, errs.ErrNotFound
}

func (stubSchoolPhotos) DeleteSchoolOwned(context.Context, string, string) error {
	return errs.ErrNotFound
}

func (stubSchoolPhotos) SchoolDefault(context.Context, corescope.Scope, string) (string, string, error) {
	return "", "", errs.ErrNotFound
}

func (stubSchoolPhotos) SetSchoolDefault(context.Context, corescope.Scope, string, *string) (*string, error) {
	return nil, errs.ErrNotFound
}

func owner(id string) corescope.Scope { return corescope.User(id) }

// actorOf 是与 scope 同源的审计主体。角色恒为 user：上传端口只收 user。
func actorOf(id string) appaudit.Actor {
	return appaudit.Actor{UserID: id, Role: coreauth.RoleUser, Label: "unknown"}
}

// ---- 用例 ----

// 上传：预处理后入库，所有者来自作用域，blob 先写。
func TestUploadStoresImage(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	raw := pngBytes(t, 12, 8)
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if rec.OwnerUserID != "u1" || rec.Mime != "image/png" || rec.Width != 12 || rec.Height != 8 {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Bytes <= 0 || !rec.CreatedAt.Equal(fixedNow) {
		t.Fatalf("record = %+v", rec)
	}
	if blobs.puts != 1 || len(blobs.data[rec.SHA256]) == 0 {
		t.Fatalf("blob 未写入: puts=%d", blobs.puts)
	}
}

// appRand 按脚本返回四边比例，实现 core/image.Rand。
// 绘制顺序与 core/image 一致：左、右、上、下。
type appRand struct {
	vals []int
	i    int
}

func (r *appRand) IntN(int) int {
	if r.i >= len(r.vals) {
		return 0
	}
	v := r.vals[r.i]
	r.i++
	return v
}

// 判据 4：上传写一行 photo.upload 审计。
// detail 只含四边比例与输出摘要（无 PII、无自由文本），
// TargetID 是落库行 id，追加发生在事务内；审计失败则上传失败。
func TestUploadWritesAudit(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	audits := &fakeAudit{}
	svc, err := appphotos.NewService(appphotos.Deps{
		Store: store, Blobs: blobs, Audit: audits, Tx: &fakeTx{audit: audits, store: store},
		Clock:        coreclock.Fixed{T: fixedNow},
		Options:      appphotos.Options{MaxPixels: 4_000_000, MaxSidePx: 4096, Crop: true, Rand: &appRand{vals: []int{3, 7, 0, 10}}},
		Accounts:     stubAccounts{},
		SchoolPhotos: stubSchoolPhotos{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 100, 80))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if len(audits.entries) != 1 {
		t.Fatalf("审计行数 = %d, want 1", len(audits.entries))
	}
	e := audits.entries[0]
	if e.Action != coreaudit.ActionPhotoUpload {
		t.Fatalf("Action = %q, want %q", e.Action, coreaudit.ActionPhotoUpload)
	}
	if e.TargetType != "photo" || e.TargetID != rec.ID {
		t.Fatalf("Target = %s/%s, want photo/%s", e.TargetType, e.TargetID, rec.ID)
	}
	if e.ActorUserID != "u1" || e.ActorRole != coreauth.RoleUser || e.ActorLabel != "unknown" {
		t.Fatalf("Actor = %+v", e)
	}
	if !audits.inTx[0] {
		t.Fatal("审计追加未在事务内运行")
	}
	want := map[string]any{
		"crop_l": 3, "crop_r": 7, "crop_t": 0, "crop_b": 10,
		"sha256": hex.EncodeToString(rec.SHA256[:]),
	}
	if !reflect.DeepEqual(e.Detail, want) {
		t.Fatalf("Detail = %+v, want %+v", e.Detail, want)
	}
	// 值必须能过审计链编码：键在白名单、形状合法。
	if _, err := coreaudit.EncodeDetail(e.Detail); err != nil {
		t.Fatalf("detail 编码被拒绝: %v", err)
	}
}

// 默认关闭裁切：上传成功且不缩小，审计 detail 形状不变、四边比例全 0。
// 关闭时 detail 仍无条件含 crop_* 四键，值归零。
func TestUploadCropDisabledAuditsZeroSides(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, audits := newService(t, store, blobs)
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 100, 80))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if rec.Width != 100 || rec.Height != 80 {
		t.Fatalf("尺寸 = %dx%d, want 100x80（默认不裁）", rec.Width, rec.Height)
	}
	if len(audits.entries) != 1 {
		t.Fatalf("审计行数 = %d, want 1", len(audits.entries))
	}
	want := map[string]any{
		"crop_l": 0, "crop_r": 0, "crop_t": 0, "crop_b": 0,
		"sha256": hex.EncodeToString(rec.SHA256[:]),
	}
	if !reflect.DeepEqual(audits.entries[0].Detail, want) {
		t.Fatalf("Detail = %+v, want %+v", audits.entries[0].Detail, want)
	}
}

// 审计追加失败必须让上传失败且不落行：审计是入库的一部分，不是旁路。
func TestUploadFailsWhenAuditFails(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	audits := &fakeAudit{fail: errors.New("chain locked")}
	svc, err := appphotos.NewService(appphotos.Deps{
		Store: store, Blobs: blobs, Audit: audits, Tx: &fakeTx{audit: audits, store: store},
		Clock:        coreclock.Fixed{T: fixedNow},
		Options:      appphotos.Options{MaxPixels: 4_000_000, MaxSidePx: 4096},
		Accounts:     stubAccounts{},
		SchoolPhotos: stubSchoolPhotos{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 20, 20)); err == nil {
		t.Fatal("审计失败时上传必须报错")
	}
	if len(store.recs) != 0 {
		t.Fatalf("审计失败仍落了 %d 行", len(store.recs))
	}
}

// 无效字节与空输入必须报 validation，且不写 blob。
func TestUploadRejectsInvalid(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("not an image")} {
		store, blobs := newFakeStore(), newFakeBlobs()
		svc, _ := newService(t, store, blobs)
		_, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
		if err == nil {
			t.Fatal("应报错")
		}
		if code := errs.From(err).Code; code != errs.CodeValidation {
			t.Fatalf("错误码 = %q", code)
		}
		if blobs.puts != 0 {
			t.Fatal("校验失败不得写 blob")
		}
	}
}

// 上传只接受 owner 作用域；admin/master 作用域与无效作用域都拒绝。
// 角色在入口层收敛：/api/me/* 用会话 userID 构造 Scope.User。
func TestUploadRoleGate(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	raw := pngBytes(t, 4, 4)
	for name, scope := range map[string]corescope.Scope{
		"admin":  corescope.Admin([]string{"s1"}),
		"master": corescope.Master(),
	} {
		if _, err := svc.Upload(context.Background(), scope, actorOf("u1"), raw); err == nil {
			t.Fatalf("%s 上传应被拒绝", name)
		} else if code := errs.From(err).Code; code != errs.CodeForbidden {
			t.Fatalf("%s 错误码 = %q, want forbidden", name, code)
		}
	}
	if _, err := svc.Upload(context.Background(), corescope.Scope{}, actorOf("u1"), raw); err == nil {
		t.Fatal("无效作用域应被拒绝")
	}
}

// 同一用户重复上传同一字节返回同一行；不同用户各自一行。
func TestUploadDedupesPerOwner(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	raw := pngBytes(t, 6, 6)
	first, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if first.ID != second.ID || len(store.recs) != 1 {
		t.Fatalf("未去重: %s vs %s, rows=%d", first.ID, second.ID, len(store.recs))
	}
	other, err := svc.Upload(context.Background(), owner("u2"), actorOf("u2"), raw)
	if err != nil {
		t.Fatalf("other owner: %v", err)
	}
	if other.ID == first.ID {
		t.Fatal("不同所有者不应共用行")
	}
}

// 配额拒绝：Store 返回 corephoto.ErrDailyUploadQuota 时 Upload 映射为
// 429 rate_limited，不写 photo.upload 审计；窗口参数是 now-24h 与 50。
// blob Put 允许已发生：实现顺序是先写 blob 再入库，未引用 blob 由 GC 回收。
func TestUploadDailyQuotaMapsToRateLimited(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	store.quotaErr = corephoto.ErrDailyUploadQuota
	svc, audits := newService(t, store, blobs)
	if _, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 8, 8)); err == nil {
		t.Fatal("超配额必须报错")
	} else if code := errs.From(err).Code; code != errs.CodeRateLimited {
		t.Fatalf("错误码 = %q, want rate_limited", code)
	}
	if len(audits.entries) != 0 {
		t.Fatalf("配额拒绝仍写了 %d 行审计", len(audits.entries))
	}
	wantSince := fixedNow.Add(-24 * time.Hour)
	if !store.quotaSince.Equal(wantSince) {
		t.Fatalf("窗口起点 = %v, want %v", store.quotaSince, wantSince)
	}
	if store.quotaLimit != corephoto.MaxDailyUploads {
		t.Fatalf("配额上限 = %d, want %d", store.quotaLimit, corephoto.MaxDailyUploads)
	}
}

// 跨用户读取与已软删读取都返回 not_found；软删写 photo.delete 审计。
func TestGetScopesAndDelete(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, audits := newService(t, store, blobs)
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 5, 5))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := svc.Get(context.Background(), owner("u2"), rec.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("跨用户错误 = %v", err)
	}
	deleted, err := svc.Delete(context.Background(), owner("u1"), rec.ID, actorOf("u1"))
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !deleted.Deleted() {
		t.Fatal("删除后 DeletedAt 为空")
	}
	if len(audits.entries) != 2 { // upload + delete
		t.Fatalf("audit rows = %d, want 2", len(audits.entries))
	}
	entry := audits.entries[1]
	if entry.Action != coreaudit.ActionPhotoDelete {
		t.Fatalf("delete action = %q, want %q", entry.Action, coreaudit.ActionPhotoDelete)
	}
	if entry.TargetType != "photo" || entry.TargetID != rec.ID {
		t.Fatalf("delete target = %s/%s, want photo/%s", entry.TargetType, entry.TargetID, rec.ID)
	}
	if entry.ActorUserID != "u1" || entry.ActorRole != coreauth.RoleUser {
		t.Fatalf("delete actor = %s/%s, want u1/user", entry.ActorUserID, entry.ActorRole)
	}
	if entry.Detail["photo_id"] != rec.ID {
		t.Fatalf("delete detail = %#v, want photo_id=%s", entry.Detail, rec.ID)
	}
	if !audits.inTx[1] {
		t.Fatal("photo.delete audit must run inside the delete transaction")
	}
	if _, err := svc.Get(context.Background(), owner("u1"), rec.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("删除后仍可读: %v", err)
	}
	again, err := svc.Delete(context.Background(), owner("u1"), rec.ID, actorOf("u1"))
	if err != nil || again.ID != rec.ID {
		t.Fatalf("重复删除应幂等: %v, %+v", err, again)
	}
	if len(audits.entries) != 2 {
		t.Fatalf("幂等重放写了重复审计: %d rows, want 2 (upload + first delete)", len(audits.entries))
	}
	// 重新上传同字节应恢复同一行。
	restored, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 5, 5))
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.ID != rec.ID || restored.Deleted() {
		t.Fatalf("未恢复同一行: %+v", restored)
	}
}

// 保留期物理删除按批次写 photo.purge：系统 actor、detail 只含 count、与删除同事务。
func TestPurgeWritesSystemAudit(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, audits := newService(t, store, blobs)
	store.recs["photo-old"] = corephoto.Record{
		ID: "photo-old", OwnerUserID: "u1",
		CreatedAt: fixedNow.Add(-100 * 24 * time.Hour),
	}
	n, err := svc.Purge(context.Background(), 10)
	if err != nil || n != 1 {
		t.Fatalf("Purge = (%d, %v), want (1, nil)", n, err)
	}
	if len(audits.entries) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(audits.entries))
	}
	entry := audits.entries[0]
	if entry.Action != coreaudit.ActionPhotoPurge {
		t.Fatalf("action = %q, want %q", entry.Action, coreaudit.ActionPhotoPurge)
	}
	if entry.ActorLabel != "system:purge" || entry.ActorUserID != "" || entry.ActorRole != "" {
		t.Fatalf("system actor = %q/%q/%q, want system:purge with no user or role",
			entry.ActorLabel, entry.ActorUserID, entry.ActorRole)
	}
	if entry.Detail["count"] != int64(1) {
		t.Fatalf("detail = %#v, want count=1", entry.Detail)
	}
	if !audits.inTx[0] {
		t.Fatal("photo.purge audit must run inside the purge transaction")
	}
}

// 保留期：缺省取 core/photo 的单一定义；闭集之外拒绝；每次成功写入恰一条审计。
func TestRetention(t *testing.T) {
	svc, audits := newService(t, newFakeStore(), newFakeBlobs())
	days, err := svc.Retention(context.Background(), owner("u1"))
	if err != nil || days != corephoto.DefaultRetentionDays {
		t.Fatalf("缺省保留期 = %d, %v", days, err)
	}
	if _, err := svc.SetRetention(context.Background(), owner("u1"), 45, actorOf("u1")); err == nil {
		t.Fatal("非闭集值应被拒绝")
	}
	if len(audits.entries) != 0 {
		t.Fatalf("拒绝的写入不得产审计: %+v", audits.entries)
	}
	for i, want := range corephoto.RetentionDays() {
		got, err := svc.SetRetention(context.Background(), owner("u1"), want, actorOf("u1"))
		if err != nil || got != want {
			t.Fatalf("set %d = %d, %v", want, got, err)
		}
		if len(audits.entries) != i+1 {
			t.Fatalf("审计行数 = %d, want %d", len(audits.entries), i+1)
		}
		entry := audits.entries[i]
		if entry.Action != coreaudit.ActionPhotoRetention || entry.TargetType != "user" ||
			entry.TargetID != "u1" || entry.ActorUserID != "u1" {
			t.Fatalf("entry = %+v", entry)
		}
		if entry.Detail["field"] != "retention_days" || entry.Detail["retention_days"] != want {
			t.Fatalf("detail = %+v, want retention_days %d", entry.Detail, want)
		}
		if !audits.inTx[i] {
			t.Fatal("photo.retention audit must run inside the transaction")
		}
	}
	if _, err := svc.Retention(context.Background(), corescope.Admin([]string{"s1"})); err == nil {
		t.Fatal("admin 不应有保留期端点")
	}
}

// 保留期审计失败整体回滚；跨用户 actor 拒绝且零写入零审计。
func TestRetentionAuditFailureRollsBackAndRejectsOtherActor(t *testing.T) {
	store := newFakeStore()
	svc, audits := newService(t, store, newFakeBlobs())
	if _, err := svc.SetRetention(context.Background(), owner("u1"), 30, actorOf("u2")); err == nil ||
		errs.From(err).Code != errs.CodeForbidden {
		t.Fatalf("cross-user actor err = %v, want forbidden", err)
	}
	if len(store.retention) != 0 || len(audits.entries) != 0 {
		t.Fatalf("拒绝写入有副作用: retention=%v audit=%d", store.retention, len(audits.entries))
	}
	audits.fail = errors.New("audit down")
	if _, err := svc.SetRetention(context.Background(), owner("u1"), 30, actorOf("u1")); err == nil {
		t.Fatal("audit failure must fail the write")
	}
	if got, ok := store.retention["u1"]; ok {
		t.Fatalf("audit failure left retention=%d", got)
	}
}

// 到期清理按用户保留期执行；未到期的行保留。
func TestPurgeExpired(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	old := fixedNow.Add(-100 * 24 * time.Hour)
	store.recs["photo-old"] = corephoto.Record{ID: "photo-old", OwnerUserID: "u1", CreatedAt: old}
	store.recs["photo-new"] = corephoto.Record{ID: "photo-new", OwnerUserID: "u1", CreatedAt: fixedNow}
	n, err := svc.Purge(context.Background(), 10)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 1 {
		t.Fatalf("删除行数 = %d, want 1", n)
	}
	if _, ok := store.recs["photo-new"]; !ok {
		t.Fatal("未到期行被删")
	}
}

// Purge 循环调用仓储直到 0 行：单次大事务会被批大小限制。
func TestPurgeLoopsUntilEmpty(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	old := fixedNow.Add(-100 * 24 * time.Hour)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("photo-%d", i)
		store.recs[id] = corephoto.Record{ID: id, OwnerUserID: "u1", CreatedAt: old}
	}
	n, err := svc.Purge(context.Background(), 2)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 5 {
		t.Fatalf("删除行数 = %d, want 5", n)
	}
	if len(store.recs) != 0 {
		t.Fatalf("残留行 = %d", len(store.recs))
	}
	// 2+2+1 后必须再问一次拿 0，否则「删满一批」会被当成清空。
	if store.purgeCalls != 4 {
		t.Fatalf("清理调用次数 = %d, want 4", store.purgeCalls)
	}
}

// blob 回收只删无引用且超过安全期的文件。
// 引用集合含软删行；未满 1h 的新 blob 必须保留（上传事务未提交窗口）。
func TestCollectBlobsRespectsReferencesAndSafetyWindow(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)

	live := digestOf(1)
	deleted := digestOf(2)
	fresh := digestOf(3)
	stale := digestOf(4)
	store.recs["photo-live"] = corephoto.Record{ID: "photo-live", OwnerUserID: "u1", SHA256: live}
	store.recs["photo-deleted"] = corephoto.Record{
		ID: "photo-deleted", OwnerUserID: "u1", SHA256: deleted,
		DeletedAt: &fixedNow,
	}
	for _, sha := range [][32]byte{live, deleted, fresh, stale} {
		blobs.data[sha] = []byte("blob")
	}
	// 被引用的 blob 也做旧：否则安全期会掩盖「漏查引用集合」的缺陷。
	blobs.mods[live] = fixedNow.Add(-2 * time.Hour)
	blobs.mods[deleted] = fixedNow.Add(-2 * time.Hour)
	blobs.mods[fresh] = fixedNow.Add(-30 * time.Minute)
	blobs.mods[stale] = fixedNow.Add(-2 * time.Hour)

	removed, err := svc.CollectBlobs(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if removed != 1 || len(blobs.removed) != 1 || blobs.removed[0] != stale {
		t.Fatalf("删除数 = %d, 顺序 = %x", removed, blobs.removed)
	}
	for name, sha := range map[string][32]byte{"live": live, "deleted": deleted, "fresh": fresh} {
		if _, ok := blobs.data[sha]; !ok {
			t.Fatalf("%s blob 被误删", name)
		}
	}
}

// 去重上传必须刷新 blob 修改时间。
// 否则「删后重传」的文件仍是旧时间，回收方会在新行提交前删掉它。
func TestUploadRefreshesBlobTimestampOnDedup(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	raw := pngBytes(t, 20, 20)

	first, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	// Put 对已存在摘要不重写文件；把时间做旧，模拟很久以前落盘的那一份。
	blobs.mods[first.SHA256] = fixedNow.Add(-2 * time.Hour)

	if _, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw); err != nil {
		t.Fatalf("dedup upload: %v", err)
	}
	if got := blobs.mods[first.SHA256]; !got.Equal(fixedNow) {
		t.Fatalf("去重上传后修改时间 = %v, want %v（未刷新会被回收）", got, fixedNow)
	}
}

// 回收扫描与上传必须互斥。
// 没有互斥时，去重 Touch 可以落在 List 快照之后；
// 回收按过期 mtime 删文件，随后行提交，留下悬空行。
func TestCollectBlobsExcludesConcurrentUpload(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	raw := pngBytes(t, 20, 20)

	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
	if err != nil {
		t.Fatalf("seed upload: %v", err)
	}
	// 去掉行引用并把文件做旧：回收会把它当无引用旧件。
	delete(store.recs, rec.ID)
	delete(store.byKey, keyOf(rec))
	blobs.mods[rec.SHA256] = fixedNow.Add(-2 * time.Hour)

	store.refsEntered = make(chan struct{})
	store.refsRelease = make(chan struct{})
	gcDone := make(chan struct{})
	var gcRemoved int
	var gcErr error
	go func() {
		defer close(gcDone)
		gcRemoved, gcErr = svc.CollectBlobs(context.Background())
	}()
	<-store.refsEntered

	uploadDone := make(chan error, 1)
	go func() {
		_, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), raw)
		uploadDone <- err
	}()
	select {
	case err := <-uploadDone:
		t.Fatalf("上传未被回收锁挡住，交错窗口仍开着: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(store.refsRelease)
	<-gcDone
	if gcErr != nil {
		t.Fatalf("collect: %v", gcErr)
	}
	if gcRemoved != 1 {
		t.Fatalf("回收删除数 = %d, want 1", gcRemoved)
	}
	if err := <-uploadDone; err != nil {
		t.Fatalf("upload after collect: %v", err)
	}
	if _, ok := blobs.data[rec.SHA256]; !ok {
		t.Fatal("行已提交但 blob 被删：悬空行")
	}
	found := false
	for _, r := range store.recs {
		if r.SHA256 == rec.SHA256 {
			found = true
		}
	}
	if !found {
		t.Fatal("上传未落行")
	}
}

// Touch 失败时上传报错且不落行；已落盘的 blob 留给回收。
func TestUploadFailsWhenTouchFails(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	blobs.touchErr = errors.New("chtimes failed")

	if _, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 20, 20)); err == nil {
		t.Fatal("Touch 失败时上传必须报错")
	}
	if len(store.recs) != 0 {
		t.Fatalf("Touch 失败仍落了 %d 行", len(store.recs))
	}
}

// 回收计数只认真实删除：清单里有、删除时已不在的文件不计数。
func TestCollectBlobsCountsOnlyRealRemovals(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	gone := digestOf(9)
	blobs.data[gone] = []byte("blob")
	blobs.mods[gone] = fixedNow.Add(-2 * time.Hour)
	blobs.removeMiss = true

	removed, err := svc.CollectBlobs(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if removed != 0 {
		t.Fatalf("删除数 = %d, want 0（文件已不在，不得计入）", removed)
	}
}

// Sweep 先删行再回收 blob；结果分别计数。
func TestSweepReportsRowsAndBlobs(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	old := digestOf(5)
	store.recs["photo-old"] = corephoto.Record{ID: "photo-old", OwnerUserID: "u1", SHA256: old, CreatedAt: fixedNow.Add(-100 * 24 * time.Hour)}
	blobs.data[old] = []byte("blob")
	blobs.mods[old] = fixedNow.Add(-2 * time.Hour)

	res, err := svc.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if res.RowsDeleted != 1 || res.BlobsDeleted != 1 {
		t.Fatalf("结果 = %+v, want 1 row 1 blob", res)
	}
}

// 循环启动即清理；一次失败不终止循环；取消后 1s 内返回。
func TestRetentionLoopRetriesAfterErrorAndStops(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	store.recs["photo-old"] = corephoto.Record{
		ID: "photo-old", OwnerUserID: "u1",
		CreatedAt: fixedNow.Add(-100 * 24 * time.Hour),
	}
	store.purgeFailures = 1
	store.purged = make(chan struct{})
	loop, err := appphotos.NewRetentionLoop(appphotos.RetentionOptions{
		Service:  svc,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval: 10 * time.Millisecond,
		Batch:    10,
	})
	if err != nil {
		t.Fatalf("NewRetentionLoop: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); loop.Run(ctx) }()

	select {
	case <-store.purged:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("失败后循环没有继续下一轮")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消后 Run 未在 1s 内返回")
	}
	if _, ok := store.recs["photo-old"]; ok {
		t.Fatal("到期行仍在")
	}
	if store.purgeCalls < 2 {
		t.Fatalf("清理调用次数 = %d, want >= 2", store.purgeCalls)
	}
}

// digestOf 构造形状合法的测试摘要。
func digestOf(seed byte) [32]byte {
	var sha [32]byte
	for i := range sha {
		sha[i] = seed
	}
	return sha
}

// Open 返回可读字节流；跨用户被拒绝。
func TestOpenStreamsBlob(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 7, 7))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	got, body, err := svc.Open(context.Background(), owner("u1"), rec.ID)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = body.Close() }()
	if got.ID != rec.ID {
		t.Fatalf("record = %+v", got)
	}
	raw, err := io.ReadAll(body)
	if err != nil || len(raw) == 0 {
		t.Fatalf("read = %d bytes, %v", len(raw), err)
	}
	if _, _, err := svc.Open(context.Background(), owner("u2"), rec.ID); !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("跨用户 open = %v", err)
	}
}

// admin 与 master 不得读、列、删用户的图片：本切片没有账号—图片关系。
// 这条钉同时是 P5-B pg 实现的规格：非 user 作用域返回 not_found。
func TestAdminCannotTouchPhotos(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	rec, err := svc.Upload(context.Background(), owner("u1"), actorOf("u1"), pngBytes(t, 5, 5))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	for name, scope := range map[string]corescope.Scope{
		"admin":  corescope.Admin([]string{"s1"}),
		"master": corescope.Master(),
	} {
		if _, err := svc.Get(context.Background(), scope, rec.ID); !errors.Is(err, errs.ErrNotFound) {
			t.Fatalf("%s Get = %v, want not_found", name, err)
		}
		if _, _, err := svc.Open(context.Background(), scope, rec.ID); !errors.Is(err, errs.ErrNotFound) {
			t.Fatalf("%s Open = %v, want not_found", name, err)
		}
		if _, err := svc.Delete(context.Background(), scope, rec.ID, actorOf("u1")); err == nil {
			t.Fatalf("%s Delete 应被拒绝", name)
		} else if code := errs.From(err).Code; code != errs.CodeForbidden {
			t.Fatalf("%s Delete 错误码 = %q, want forbidden", name, code)
		}
		if _, err := svc.List(context.Background(), scope, "", 10); err == nil {
			t.Fatalf("%s List 应被拒绝", name)
		} else if code := errs.From(err).Code; code != errs.CodeForbidden {
			t.Fatalf("%s List 错误码 = %q, want forbidden", name, code)
		}
	}
}

// 学校默认图写入只给 admin：master 与 user 在进存储前被拒。
// 契约把 PUT default-photo 收窄为 [admin]；master 只保留 GET 引用。
func TestSetSchoolDefaultRoleGate(t *testing.T) {
	store, blobs := newFakeStore(), newFakeBlobs()
	svc, _ := newService(t, store, blobs)
	schoolID := "01900000-0000-7000-8000-000000000001"
	for name, scope := range map[string]corescope.Scope{
		"master": corescope.Master(),
		"user":   corescope.User("u1"),
	} {
		_, err := svc.SetSchoolDefault(context.Background(), scope, schoolID, nil, actorOf("u1"))
		if code := errs.From(err).Code; code != errs.CodeForbidden {
			t.Fatalf("%s = %q, want forbidden", name, code)
		}
	}
	// admin 过角色门；stub 不认任何院校，故在存储面回 not_found。
	_, err := svc.SetSchoolDefault(context.Background(), corescope.Admin([]string{"s1"}), schoolID, nil, actorOf("u1"))
	if code := errs.From(err).Code; code != errs.CodeNotFound {
		t.Fatalf("admin = %q, want not_found from the stub", code)
	}
}
