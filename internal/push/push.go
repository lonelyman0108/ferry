// Package push 把来源的当前值推送到目的地：按映射渲染输出变量，排队执行，失败按指数退避重试。
package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/dest"
	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/rules"
	"github.com/lonelyman0108/ferry/internal/secret"
	"github.com/lonelyman0108/ferry/internal/store"
)

// 重试、并发与历史任务保留默认值。
const (
	MaxAttempts = 5
	RetryBase   = 30 * time.Second
	// stuckAfter 之后还处于运行中的任务视为进程中途退出，重新排队。
	stuckAfter = 10 * time.Minute
	// maxDestinationConcurrency 限制跨不同目的地的并发推送数，防止单个慢目的地拖慢其余目的地。
	maxDestinationConcurrency = 4
	// DefaultKeepDays 与 DefaultKeepPerBinding 是清理历史终态推送记录的默认保留策略。
	DefaultKeepDays       = 90
	DefaultKeepPerBinding = 200
	deleteChunkSize       = 500
)

// Service 执行推送。Adapter 按目的地创建适配器，由调用方注入（解密配置需要主密钥）。
type Service struct {
	DB      *gorm.DB
	Box     *secret.Box
	Bus     *events.Bus
	Now     func() time.Time
	Adapter func(store.Destination) (dest.Adapter, error)

	lockMu       sync.Mutex
	bindingLocks map[uint]*sync.Mutex

	wakeMu  sync.Mutex
	wakeCh  chan struct{}
	extWake chan<- struct{}
}

// Wake 返回在有推送任务入队或重置时触发的非阻塞唤醒通道。
func (s *Service) Wake() <-chan struct{} {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.wakeCh == nil {
		s.wakeCh = make(chan struct{}, 1)
	}
	return s.wakeCh
}

// SetWake 注册外部唤醒通道，有推送任务入队或重置时做非阻塞发送。
func (s *Service) SetWake(ch chan<- struct{}) {
	s.wakeMu.Lock()
	s.extWake = ch
	s.wakeMu.Unlock()
}

func (s *Service) notifyWake() {
	s.wakeMu.Lock()
	ch := s.wakeCh
	ext := s.extWake
	s.wakeMu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if ext != nil {
		select {
		case ext <- struct{}{}:
		default:
		}
	}
}

func (s *Service) bindingLock(bindingID uint) *sync.Mutex {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	if s.bindingLocks == nil {
		s.bindingLocks = map[uint]*sync.Mutex{}
	}
	mu, ok := s.bindingLocks[bindingID]
	if !ok {
		mu = &sync.Mutex{}
		s.bindingLocks[bindingID] = mu
	}
	return mu
}

// Enqueue 为映射排一个推送任务；同一映射同一身份已有排队中的任务时复用它，并重置重试计数和立即执行时间。
func (s *Service) Enqueue(ctx context.Context, b store.Binding, identityID *uint, trigger string) (store.PushJob, error) {
	if b.Mode == store.ModeJoined {
		identityID = nil
	}
	db := s.DB.WithContext(ctx)
	now := s.Now()
	var job store.PushJob
	q := db.Where("binding_id = ? AND status = ?", b.ID, store.PushQueued)
	if identityID == nil {
		q = q.Where("identity_id IS NULL")
	} else {
		q = q.Where("identity_id = ?", *identityID)
	}
	err := q.First(&job).Error
	if err == nil {
		updates := map[string]any{
			"next_attempt_at": now,
			"attempts":        0,
		}
		if trigger != "" {
			updates["trigger"] = trigger
			job.Trigger = trigger
		}
		if uerr := db.Model(&store.PushJob{}).Where("id = ? AND status = ?", job.ID, store.PushQueued).Updates(updates).Error; uerr != nil {
			return job, uerr
		}
		job.NextAttemptAt = now
		job.Attempts = 0
		s.notifyWake()
		return job, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return job, err
	}
	job = store.PushJob{BindingID: b.ID, IdentityID: identityID, Status: store.PushQueued, NextAttemptAt: now, Trigger: trigger, CreatedAt: now}
	if err := db.Create(&job).Error; err != nil {
		return job, err
	}
	s.notifyWake()
	return job, nil
}

// PushNow 为推送规则排队并立即执行一次推送，与后台 Worker 共用按 binding_id 的互斥保护，返回执行后的任务记录。
func (s *Service) PushNow(ctx context.Context, b store.Binding, identityID *uint, trigger string) (store.PushJob, error) {
	job, err := s.Enqueue(ctx, b, identityID, trigger)
	if err != nil {
		return store.PushJob{}, err
	}
	if _, err := s.Run(ctx, job.ID); err != nil {
		return job, err
	}
	if err := s.DB.WithContext(ctx).First(&job, job.ID).Error; err != nil {
		return job, err
	}
	return job, nil
}

// OnEvent 订阅事件总线：当前值变化时，给这个来源所有启用的映射排推送。
func (s *Service) OnEvent(e events.Event) {
	if e.Type != events.ValueUpdated {
		return
	}
	ctx := context.Background()
	var bs []store.Binding
	if err := s.DB.WithContext(ctx).Where("source_id = ? AND enabled = ?", e.SourceID, true).Find(&bs).Error; err != nil {
		slog.Error("查询推送规则失败", "err", err)
		return
	}
	trigger := events.ValueUpdated
	if e.Cause != "" {
		trigger = e.Cause
	}
	ident := e.IdentityID
	for _, b := range bs {
		if _, err := s.Enqueue(ctx, b, &ident, trigger); err != nil {
			slog.Error("排推送任务失败", "binding", b.ID, "err", err)
		}
	}
}

// ProcessDue 执行所有到期的任务，返回执行的个数。
// 不同目的地之间以有界并发（最多 4 路）执行，同一目的地内的任务按顺序执行。
func (s *Service) ProcessDue(ctx context.Context) (int, error) {
	db := s.DB.WithContext(ctx)
	now := s.Now()
	if err := db.Model(&store.PushJob{}).Where("status = ? AND next_attempt_at < ?", store.PushRunning, now.Add(-stuckAfter)).
		Update("status", store.PushQueued).Error; err != nil {
		return 0, err
	}
	var due []struct {
		ID        uint
		BindingID uint
	}
	if err := db.Model(&store.PushJob{}).Select("id", "binding_id").
		Where("status = ? AND next_attempt_at <= ?", store.PushQueued, now).
		Order("id").Find(&due).Error; err != nil {
		return 0, err
	}
	if len(due) == 0 {
		return 0, nil
	}

	bindingSet := make(map[uint]bool, len(due))
	bindingIDs := make([]uint, 0, len(due))
	for _, item := range due {
		if !bindingSet[item.BindingID] {
			bindingSet[item.BindingID] = true
			bindingIDs = append(bindingIDs, item.BindingID)
		}
	}
	var bindings []store.Binding
	if err := db.Select("id", "destination_id").Where("id IN ?", bindingIDs).Find(&bindings).Error; err != nil {
		return 0, err
	}
	destByBinding := make(map[uint]uint, len(bindings))
	for _, b := range bindings {
		destByBinding[b.ID] = b.DestinationID
	}

	groups := map[uint][]uint{}
	var destIDs []uint
	for _, item := range due {
		destID := destByBinding[item.BindingID]
		if _, exists := groups[destID]; !exists {
			destIDs = append(destIDs, destID)
		}
		groups[destID] = append(groups[destID], item.ID)
	}
	sort.Slice(destIDs, func(i, j int) bool { return destIDs[i] < destIDs[j] })

	if len(destIDs) == 1 {
		n := 0
		for _, id := range groups[destIDs[0]] {
			ran, err := s.Run(ctx, id)
			if err != nil {
				return n, err
			}
			if ran {
				n++
			}
		}
		return n, nil
	}

	sem := make(chan struct{}, maxDestinationConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := 0
	var firstErr error

	for _, destID := range destIDs {
		jobIDs := groups[destID]
		wg.Add(1)
		go func(ids []uint) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			for _, id := range ids {
				if ctx.Err() != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = ctx.Err()
					}
					mu.Unlock()
					return
				}
				ran, err := s.Run(ctx, id)
				mu.Lock()
				if ran {
					total++
				}
				if err != nil && firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				if err != nil {
					return
				}
			}
		}(jobIDs)
	}
	wg.Wait()
	return total, firstErr
}

// Run 执行一个任务。先用带条件的 UPDATE 认领，同一任务不会被执行两次；
// 同一 binding_id 在进程内互斥执行，避免后台与手动推送并发写入目标产生重复变量。
func (s *Service) Run(ctx context.Context, jobID uint) (bool, error) {
	db := s.DB.WithContext(ctx)
	now := s.Now()
	res := db.Model(&store.PushJob{}).Where("id = ? AND status = ?", jobID, store.PushQueued).
		Updates(map[string]any{"status": store.PushRunning, "next_attempt_at": now})
	if res.Error != nil || res.RowsAffected == 0 {
		return false, res.Error
	}
	var job store.PushJob
	if err := db.First(&job, jobID).Error; err != nil {
		return true, err
	}

	var failedEv *events.Event
	runErr := func() error {
		lock := s.bindingLock(job.BindingID)
		lock.Lock()
		defer lock.Unlock()

		p, d, b, err := s.build(ctx, job)
		var skip *skipError
		if errors.As(err, &skip) {
			if !d.Enabled || !b.Enabled {
				return s.finish(db, job, store.PushSkipped, "目的地或推送规则已停用", "")
			}
			return s.finish(db, job, store.PushSkipped, skip.reason, "")
		}
		if err == nil && (!d.Enabled || !b.Enabled) {
			return s.finish(db, job, store.PushSkipped, "目的地或推送规则已停用", "")
		}
		if err == nil && len(p.Vars) == 0 {
			return s.finish(db, job, store.PushSkipped, "无可推送的变量（尚无已生效身份）", "")
		}
		if err == nil {
			var a dest.Adapter
			if a, err = s.Adapter(d); err == nil {
				err = a.Upsert(ctx, p)
			}
		}
		names := make([]string, 0, len(p.Vars))
		for _, v := range p.Vars {
			names = append(names, v.Name)
		}
		if err == nil {
			return s.finish(db, job, store.PushSuccess, "", strings.Join(names, ","))
		}

		job.Attempts++
		permanent := errors.Is(err, errPermanent)
		if permanent || job.Attempts >= MaxAttempts {
			if ferr := s.finish(db, job, store.PushFailed, err.Error(), strings.Join(names, ",")); ferr != nil {
				return ferr
			}
			detail := err.Error()
			if d.Name != "" {
				detail = d.Name + "：" + detail
			}
			ev := events.Event{
				Type:          events.PushFailed,
				At:            s.Now(),
				SourceID:      b.SourceID,
				SourceKey:     p.SourceKey,
				SourceName:    p.SourceName,
				DestinationID: d.ID,
				IdentityKey:   p.IdentityKey,
				Fields:        names,
				Detail:        store.TruncateUTF8(detail, 255),
			}
			failedEv = &ev
			return nil
		}
		wait := RetryBase << (job.Attempts - 1)
		return db.Model(&store.PushJob{}).Where("id = ?", job.ID).Updates(map[string]any{
			"status": store.PushQueued, "attempts": job.Attempts, "next_attempt_at": s.Now().Add(wait), "last_error": store.TruncateUTF8(err.Error(), 512),
		}).Error
	}()
	if runErr != nil {
		return true, runErr
	}
	if failedEv != nil {
		s.Bus.Publish(*failedEv)
	}
	return true, nil
}

func (s *Service) finish(db *gorm.DB, job store.PushJob, status, lastErr, detail string) error {
	now := s.Now()
	return db.Model(&store.PushJob{}).Where("id = ?", job.ID).Updates(map[string]any{
		"status": status, "attempts": job.Attempts, "last_error": store.TruncateUTF8(lastErr, 512), "detail": store.TruncateUTF8(detail, 512), "finished_at": now,
	}).Error
}

// Cleanup 按保留策略清理过期的终态推送记录（success、failed、skipped）：
// 每个推送规则至少保留最近 keepPerBinding 条，且保留 keepDays 天内的全部记录；排队中与运行中的任务不清理。
func (s *Service) Cleanup(ctx context.Context, keepDays int, keepPerBinding int) error {
	if keepDays <= 0 {
		keepDays = DefaultKeepDays
	}
	if keepPerBinding <= 0 {
		keepPerBinding = DefaultKeepPerBinding
	}
	db := s.DB.WithContext(ctx)
	cutoff := s.Now().AddDate(0, 0, -keepDays)
	terminal := []string{store.PushSuccess, store.PushFailed, store.PushSkipped}

	var bindingIDs []uint
	if err := db.Model(&store.PushJob{}).Where("status IN ?", terminal).Distinct("binding_id").Pluck("binding_id", &bindingIDs).Error; err != nil {
		return err
	}
	for _, bid := range bindingIDs {
		var oldIDs []uint
		if err := db.Model(&store.PushJob{}).
			Where("binding_id = ? AND status IN ? AND created_at < ?", bid, terminal, cutoff).
			Order("id DESC").Pluck("id", &oldIDs).Error; err != nil {
			return err
		}
		if len(oldIDs) == 0 {
			continue
		}
		var newer int64
		if err := db.Model(&store.PushJob{}).
			Where("binding_id = ? AND status IN ? AND created_at >= ?", bid, terminal, cutoff).
			Count(&newer).Error; err != nil {
			return err
		}
		keep := keepPerBinding - int(newer)
		if keep < 0 {
			keep = 0
		}
		if keep >= len(oldIDs) {
			continue
		}
		if err := deletePushJobsByIDs(db, oldIDs[keep:]); err != nil {
			return err
		}
	}
	return nil
}

func deletePushJobsByIDs(db *gorm.DB, ids []uint) error {
	for start := 0; start < len(ids); start += deleteChunkSize {
		end := start + deleteChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		if err := db.Where("id IN ?", ids[start:end]).Delete(&store.PushJob{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// errPermanent 标记配置已被删除或无法通过重试修复的永久错误。
var errPermanent = errors.New("永久配置错误")

type permanentError struct{ msg string }

func (e *permanentError) Error() string { return e.msg }
func (e *permanentError) Unwrap() error { return errPermanent }

func permanentErrorf(format string, args ...any) error {
	return &permanentError{msg: fmt.Sprintf(format, args...)}
}

type skipError struct{ reason string }

func (e *skipError) Error() string { return e.reason }

// build 读取映射、目的地和当前值，渲染出要推送的变量。
func (s *Service) build(ctx context.Context, job store.PushJob) (dest.Push, store.Destination, store.Binding, error) {
	db := s.DB.WithContext(ctx)
	var b store.Binding
	var d store.Destination
	var src store.Source
	if err := db.First(&b, job.BindingID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return dest.Push{}, d, b, permanentErrorf("推送规则不存在")
		}
		return dest.Push{}, d, b, fmt.Errorf("查询推送规则失败：%w", err)
	}
	if err := db.First(&d, b.DestinationID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return dest.Push{}, d, b, permanentErrorf("目的地不存在")
		}
		return dest.Push{}, d, b, fmt.Errorf("查询目的地失败：%w", err)
	}
	byPos := func(tx *gorm.DB) *gorm.DB { return tx.Order("position") }
	if err := db.Preload("Fields").Preload("Outputs", byPos).First(&src, b.SourceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return dest.Push{}, d, b, permanentErrorf("来源不存在")
		}
		return dest.Push{}, d, b, fmt.Errorf("查询来源失败：%w", err)
	}
	rename := map[string]string{}
	_ = json.Unmarshal([]byte(b.Rename), &rename)
	p := dest.Push{SourceKey: src.Key, SourceName: src.Name, Vars: []dest.Var{}}
	if len(src.Outputs) == 0 {
		return p, d, b, &skipError{reason: "来源未配置输出变量"}
	}

	var identities []store.Identity
	q := db.Where("source_id = ?", src.ID).Order("id")
	if b.Mode == store.ModePerIdentity {
		if job.IdentityID == nil {
			return p, d, b, permanentErrorf("“每个身份一条”的推送任务缺少身份")
		}
		q = q.Where("id = ?", *job.IdentityID)
	}
	if err := q.Find(&identities).Error; err != nil {
		return p, d, b, err
	}
	fieldKey := map[uint]string{}
	for _, f := range src.Fields {
		fieldKey[f.ID] = f.Key
	}
	rendered := map[string][]string{}
	var firstMissingErr error
	for _, ident := range identities {
		values, err := s.currentValues(db, ident.ID, fieldKey)
		if err != nil {
			return p, d, b, err
		}
		row := map[string]string{}
		for _, o := range src.Outputs {
			t, err := rules.ParseTemplate(o.Template)
			if err != nil {
				return p, d, b, permanentErrorf("输出变量 %s %v", o.Name, err)
			}
			v, err := t.Render(values)
			if err != nil {
				if isMissingKeyRenderErr(err) {
					if firstMissingErr == nil {
						firstMissingErr = fmt.Errorf("输出变量 %s：%w", o.Name, err)
					}
					continue
				}
				return p, d, b, fmt.Errorf("输出变量 %s：%w", o.Name, err)
			}
			row[o.Name] = v
		}
		// 合成一条时各变量用 & 拼接，脚本按位置把它们一一对应；某个身份缺了任何一个变量，
		// 就整个跳过，否则后面身份的值会错位，配到别的身份上。一个身份一条时只跳过缺的那个变量。
		if b.Mode == store.ModeJoined && len(row) < len(src.Outputs) {
			continue
		}
		for name, v := range row {
			rendered[name] = append(rendered[name], v)
		}
		if b.Mode == store.ModePerIdentity {
			p.IdentityKey = ident.Key
		}
	}
	remarks := "ferry:" + src.Key
	if b.Mode == store.ModePerIdentity && len(identities) == 1 {
		remarks += ":" + identities[0].Key
	}
	for _, o := range src.Outputs {
		vals, ok := rendered[o.Name]
		if !ok {
			continue
		}
		name := o.Name
		if r := rename[o.Name]; r != "" {
			name = r
		}
		p.Vars = append(p.Vars, dest.Var{Name: name, Value: strings.Join(vals, "&"), Remarks: remarks})
	}
	if len(p.Vars) == 0 && firstMissingErr != nil {
		return p, d, b, &skipError{reason: firstMissingErr.Error()}
	}
	return p, d, b, nil
}

func isMissingKeyRenderErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "map has no entry for key")
}

func (s *Service) currentValues(db *gorm.DB, identityID uint, fieldKey map[uint]string) (map[string]string, error) {
	var vs []store.Version
	if err := db.Where("identity_id = ? AND current = ?", identityID, true).Find(&vs).Error; err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, v := range vs {
		val, err := ingest.RevealValue(s.Box, v)
		if err != nil {
			return nil, err
		}
		values[fieldKey[v.FieldID]] = val
	}
	return values, nil
}
