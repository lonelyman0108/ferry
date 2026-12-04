package ingest

import (
	"context"
	"errors"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/probe"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

// ProbeOutcome 是对单个身份执行有效性检测的结果。
type ProbeOutcome struct {
	IdentityID uint      `json:"identity_id"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	CheckedAt  time.Time `json:"checked_at"`
	DurationMs int64     `json:"duration_ms"`
}

// ProbeIdentity 用身份当前已生效的字段值执行一次有效性检测，落库记录结果；
// 若检测判定失效，则发布 value.invalid 事件。
func (s *Service) ProbeIdentity(ctx context.Context, identityID uint) (ProbeOutcome, error) {
	return s.probeIdentity(ctx, identityID, false)
}

func (s *Service) probeIdentity(ctx context.Context, identityID uint, suppressRepeatInvalid bool) (ProbeOutcome, error) {
	db := s.DB.WithContext(ctx)
	var ident store.Identity
	if err := db.First(&ident, identityID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ProbeOutcome{}, ErrNotFound
		}
		return ProbeOutcome{}, err
	}
	src, err := source.Load(ctx, s.DB, ident.SourceID)
	if err != nil {
		if errors.Is(err, source.ErrNotFound) {
			return ProbeOutcome{}, ErrNotFound
		}
		return ProbeOutcome{}, err
	}
	doc := source.FromModel(src)
	if doc.Probe == nil {
		return ProbeOutcome{}, &StateError{"该来源未配置有效性检测"}
	}
	fieldKey := make(map[uint]string, len(src.Fields))
	for _, f := range src.Fields {
		fieldKey[f.ID] = f.Key
	}
	var cur []store.Version
	if err := db.Where("identity_id = ? AND current = ? AND status = ?", ident.ID, true, store.VersionValid).Find(&cur).Error; err != nil {
		return ProbeOutcome{}, err
	}
	values := make(map[string]string, len(cur))
	fieldNames := make([]string, 0, len(cur))
	for _, v := range cur {
		key := fieldKey[v.FieldID]
		if key == "" {
			continue
		}
		val, err := s.Reveal(v)
		if err != nil {
			return ProbeOutcome{}, err
		}
		values[key] = val
		fieldNames = append(fieldNames, key)
	}
	if len(values) == 0 {
		return ProbeOutcome{}, &StateError{"该身份尚无有效的当前值"}
	}
	sort.Strings(fieldNames)

	prevStatus := ident.ProbeStatus
	start := time.Now()
	r := probe.Run(ctx, s.HTTP, *doc.Probe, values)
	durationMs := time.Since(start).Milliseconds()

	now := s.Now()
	status := store.ProbeStatusValid
	msg := store.TruncateUTF8(r.Detail, 255)
	switch {
	case r.Err != nil:
		status = store.ProbeStatusError
		msg = store.TruncateUTF8("有效性检测失败："+r.Err.Error(), 255)
	case !r.OK:
		status = store.ProbeStatusInvalid
		msg = store.TruncateUTF8(r.Detail, 255)
	}

	if err := db.Model(&store.Identity{}).Where("id = ?", ident.ID).Updates(map[string]any{
		"probe_status":     status,
		"probe_checked_at": now,
		"probe_message":    msg,
	}).Error; err != nil {
		return ProbeOutcome{}, err
	}

	if status == store.ProbeStatusInvalid && (!suppressRepeatInvalid || prevStatus != store.ProbeStatusInvalid) {
		s.Bus.Publish(events.Event{
			Type:        events.ValueInvalid,
			At:          now,
			SourceID:    src.ID,
			SourceKey:   src.Key,
			SourceName:  src.Name,
			IdentityID:  ident.ID,
			IdentityKey: ident.Key,
			Fields:      fieldNames,
			Detail:      msg,
		})
	}

	return ProbeOutcome{
		IdentityID: ident.ID,
		Status:     status,
		Message:    msg,
		CheckedAt:  now,
		DurationMs: durationMs,
	}, nil
}

// CheckPeriodicProbes 对配置了定期检测间隔（ProbeIntervalHours > 0）且到期的身份执行有效性检测，
// 返回实际执行检测的身份数。
func (s *Service) CheckPeriodicProbes(ctx context.Context) (int, error) {
	db := s.DB.WithContext(ctx)
	var sources []store.Source
	if err := db.Where("enabled = ? AND probe_interval_hours > 0 AND probe <> ?", true, "").Order("id").Find(&sources).Error; err != nil {
		return 0, err
	}
	now := s.Now()
	checked := 0
	for _, src := range sources {
		cutoff := now.Add(-time.Duration(src.ProbeIntervalHours) * time.Hour)
		var idents []store.Identity
		if err := db.Where("source_id = ? AND (probe_checked_at IS NULL OR probe_checked_at <= ?)", src.ID, cutoff).Order("id").Find(&idents).Error; err != nil {
			return checked, err
		}
		for _, ident := range idents {
			if err := ctx.Err(); err != nil {
				return checked, err
			}
			_, err := s.probeIdentity(ctx, ident.ID, true)
			if err != nil {
				var st *StateError
				if errors.As(err, &st) || errors.Is(err, ErrNotFound) {
					continue
				}
				return checked, err
			}
			checked++
		}
	}
	return checked, nil
}
