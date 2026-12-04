package server

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/store"
)

func joinSorted(keys []string) string {
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// mask 只露出开头和结尾各 4 个字符；太短的值整体打码。
func mask(v string) string {
	if utf8.RuneCountInString(v) <= 12 {
		return "****"
	}
	r := []rune(v)
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

type versionView struct {
	ID          uint       `json:"id"`
	Field       string     `json:"field"`
	Value       string     `json:"value"`
	Masked      bool       `json:"masked"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	Current     bool       `json:"current"`
	ExpiresAt   *time.Time `json:"expires_at"`
	SeenCount   int        `json:"seen_count"`
	LastSeenAt  time.Time  `json:"last_seen_at"`
	ActivatedAt *time.Time `json:"activated_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (s *Server) viewVersion(v store.Version, f store.Field) (versionView, error) {
	out := versionView{
		ID: v.ID, Field: f.Key, Status: v.Status, Reason: v.Reason, Current: v.Current, ExpiresAt: v.ExpiresAt,
		SeenCount: v.SeenCount, LastSeenAt: v.LastSeenAt, ActivatedAt: v.ActivatedAt, CreatedAt: v.CreatedAt,
	}
	svc, err := s.ingest()
	if err != nil {
		return out, err
	}
	val, err := svc.Reveal(v)
	if err != nil {
		return out, err
	}
	if f.Sensitive || v.Sealed {
		out.Value, out.Masked = mask(val), true
	} else {
		out.Value = val
	}
	return out, nil
}

type identityView struct {
	ID             uint       `json:"id"`
	SourceID       uint       `json:"source_id"`
	SourceKey      string     `json:"source_key"`
	SourceName     string     `json:"source_name"`
	Key            string     `json:"key"`
	Note           string     `json:"note"`
	ProbeStatus    string     `json:"probe_status,omitempty"`
	ProbeCheckedAt *time.Time `json:"probe_checked_at,omitempty"`
	ProbeMessage   string     `json:"probe_message,omitempty"`
	LastSeenAt     time.Time  `json:"last_seen_at"`
	CreatedAt      time.Time  `json:"created_at"`
	// Pending 是待审核的版本数，ExpiresAt 是当前值里最早的过期时间；只在列表里给出。
	Pending   int64      `json:"pending,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// PushStatus 是推送状态（取值见 pushState，另有 none），来源没有可用的推送规则时为空；PushedAt 是最近一次推送成功的时间。
	// 只在列表里给出。
	PushStatus string             `json:"push_status,omitempty"`
	PushedAt   *time.Time         `json:"pushed_at,omitempty"`
	Fields     []identityField    `json:"fields,omitempty"`
	Pushes     []identityPushView `json:"pushes,omitempty"`
}

type identityField struct {
	Key       string       `json:"key"`
	Name      string       `json:"name"`
	Sensitive bool         `json:"sensitive"`
	Current   *versionView `json:"current"`
	Pending   int64        `json:"pending"`
}

func (s *Server) handleListIdentities(w http.ResponseWriter, r *http.Request) {
	db := s.store().DB.WithContext(r.Context())
	q := db.Order("id")
	if key := r.URL.Query().Get("source"); key != "" {
		var src store.Source
		if err := db.Where(map[string]any{"key": key}).First(&src).Error; err != nil {
			s.writeFindError(w, r, err, "来源不存在")
			return
		}
		q = q.Where("source_id = ?", src.ID)
	}
	var idents []store.Identity
	if err := q.Find(&idents).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	var srcs []store.Source
	if err := db.Select([]string{"id", "key", "name"}).Find(&srcs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	byID := map[uint]store.Source{}
	for _, x := range srcs {
		byID[x.ID] = x
	}
	type identityCount struct {
		IdentityID uint
		N          int64
	}
	var pending []identityCount
	if err := db.Model(&store.Version{}).Select("identity_id, COUNT(*) AS n").Where("status = ? AND identity_id IS NOT NULL", store.VersionPendingReview).
		Group("identity_id").Scan(&pending).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	pendingOf := map[uint]int64{}
	for _, c := range pending {
		pendingOf[c.IdentityID] = c.N
	}
	var current []store.Version
	if err := db.Select("id", "identity_id", "expires_at").Where("current = ? AND expires_at IS NOT NULL AND identity_id IS NOT NULL", true).Find(&current).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	expiresOf := map[uint]*time.Time{}
	for _, v := range current {
		if e := expiresOf[*v.IdentityID]; e == nil || v.ExpiresAt.Before(*e) {
			expiresOf[*v.IdentityID] = v.ExpiresAt
		}
	}
	pushStates, pushedAt, err := identityPushStates(db, idents)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]identityView, 0, len(idents))
	for _, a := range idents {
		src := byID[a.SourceID]
		out = append(out, identityView{
			ID:             a.ID,
			SourceID:       a.SourceID,
			SourceKey:      src.Key,
			SourceName:     src.Name,
			Key:            a.Key,
			Note:           a.Note,
			ProbeStatus:    a.ProbeStatus,
			ProbeCheckedAt: a.ProbeCheckedAt,
			ProbeMessage:   a.ProbeMessage,
			LastSeenAt:     a.LastSeenAt,
			CreatedAt:      a.CreatedAt,
			Pending:        pendingOf[a.ID],
			ExpiresAt:      expiresOf[a.ID],
			PushStatus:     pushStates[a.ID],
			PushedAt:       pushedAt[a.ID],
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var a store.Identity
	if err := db.First(&a, id).Error; err != nil {
		s.writeFindError(w, r, err, "身份不存在")
		return
	}
	view, err := s.identityDetailWithPushes(db, a)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// identityDetailWithPushes 返回身份详情并内嵌推送状态数组。
func (s *Server) identityDetailWithPushes(db *gorm.DB, a store.Identity) (laneIdentity, error) {
	v, err := s.identityDetail(db, a)
	if err != nil {
		return laneIdentity{}, err
	}
	pushes, err := identityPushes(db, a)
	if err != nil {
		return laneIdentity{}, err
	}
	return laneIdentity{identityView: v, Pushes: pushes}, nil
}

// identityDetail 是身份详情：每个字段的当前值（敏感字段打码）和待审核的版本数。
func (s *Server) identityDetail(db *gorm.DB, a store.Identity) (identityView, error) {
	var src store.Source
	if err := db.Preload("Fields", func(tx *gorm.DB) *gorm.DB { return tx.Order("position") }).First(&src, a.SourceID).Error; err != nil {
		return identityView{}, err
	}
	var vs []store.Version
	if err := db.Where("identity_id = ? AND (current = ? OR status = ?)", a.ID, true, store.VersionPendingReview).
		Order("id DESC").Find(&vs).Error; err != nil {
		return identityView{}, err
	}
	curByField := map[uint]store.Version{}
	pendingByField := map[uint]int64{}
	for _, v := range vs {
		if v.Current {
			if _, exists := curByField[v.FieldID]; !exists {
				curByField[v.FieldID] = v
			}
		}
		if v.Status == store.VersionPendingReview {
			pendingByField[v.FieldID]++
		}
	}
	view := identityView{
		ID:             a.ID,
		SourceID:       src.ID,
		SourceKey:      src.Key,
		SourceName:     src.Name,
		Key:            a.Key,
		Note:           a.Note,
		ProbeStatus:    a.ProbeStatus,
		ProbeCheckedAt: a.ProbeCheckedAt,
		ProbeMessage:   a.ProbeMessage,
		LastSeenAt:     a.LastSeenAt,
		CreatedAt:      a.CreatedAt,
		Fields:         make([]identityField, 0, len(src.Fields)),
	}
	for _, f := range src.Fields {
		af := identityField{
			Key:       f.Key,
			Name:      f.Name,
			Sensitive: f.Sensitive,
			Pending:   pendingByField[f.ID],
		}
		if cur, ok := curByField[f.ID]; ok {
			v, err := s.viewVersion(cur, f)
			if err != nil {
				return view, err
			}
			af.Current = &v
		}
		view.Fields = append(view.Fields, af)
	}
	return view, nil
}

type probeIdentityResponse struct {
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	CheckedAt  time.Time `json:"checked_at"`
	DurationMs int64     `json:"duration_ms"`
}

// handleProbeIdentity 对身份当前已生效字段执行一次主动有效性检测，落库记录结果并写审计。
func (s *Server) handleProbeIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	svc, err := s.ingest()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	res, err := svc.ProbeIdentity(r.Context(), id)
	var st *ingest.StateError
	switch {
	case errors.Is(err, ingest.ErrNotFound):
		writeError(w, http.StatusNotFound, "身份不存在")
		return
	case errors.As(err, &st):
		writeError(w, http.StatusConflict, st.Error())
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.audit(r, identityFrom(r.Context()).actor(), "identity.probe", "identity:"+strconv.FormatUint(uint64(id), 10), res.Status)
	writeJSON(w, http.StatusOK, probeIdentityResponse{
		Status:     res.Status,
		Message:    res.Message,
		CheckedAt:  res.CheckedAt,
		DurationMs: res.DurationMs,
	})
}

type patchIdentityInput struct {
	Note *string `json:"note"`
}

// handlePatchIdentity 更新身份的备注名（裁剪空白后不超过 128 个字符），写审计并返回更新后的身份详情。
func (s *Server) handlePatchIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	var in patchIdentityInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Note == nil {
		writeError(w, http.StatusBadRequest, "缺少 note 字段")
		return
	}
	note := strings.TrimSpace(*in.Note)
	if utf8.RuneCountInString(note) > 128 {
		writeError(w, http.StatusBadRequest, "备注不超过 128 个字符")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var a store.Identity
	if err := db.First(&a, id).Error; err != nil {
		s.writeFindError(w, r, err, "身份不存在")
		return
	}
	if err := db.Model(&store.Identity{}).Where("id = ?", a.ID).Update("note", note).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	a.Note = note
	s.audit(r, identityFrom(r.Context()).actor(), "identity.update", "identity:"+strconv.FormatUint(uint64(a.ID), 10), note)
	view, err := s.identityDetailWithPushes(db, a)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// handleDeleteIdentity 删除身份及其关联版本与未执行推送任务，并写审计。
func (s *Server) handleDeleteIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var a store.Identity
	if err := db.First(&a, id).Error; err != nil {
		s.writeFindError(w, r, err, "身份不存在")
		return
	}
	svc, err := s.ingest()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := svc.DeleteIdentity(r.Context(), id); err != nil {
		if errors.Is(err, ingest.ErrNotFound) {
			writeError(w, http.StatusNotFound, "身份不存在")
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.audit(r, identityFrom(r.Context()).actor(), "identity.delete", "identity:"+strconv.FormatUint(uint64(id), 10), a.Key)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type reviewIdentityInput struct {
	Action string `json:"action"`
}

var errNoPendingReview = errors.New("该身份暂无待审核的版本")

// handleReviewIdentity 批量审核通过或驳回身份下全部待审核版本，原子落库后写审计并发布事件。
func (s *Server) handleReviewIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	var in reviewIdentityInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Action != "approve" && in.Action != "reject" {
		writeError(w, http.StatusBadRequest, "action 仅允许为 approve 或 reject")
		return
	}

	db := s.store().DB.WithContext(r.Context())
	now := s.now()
	var ev events.Event
	var reviewed int

	err := db.Transaction(func(tx *gorm.DB) error {
		var a store.Identity
		if err := tx.First(&a, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ingest.ErrNotFound
			}
			return err
		}
		var src store.Source
		if err := tx.Preload("Fields").First(&src, a.SourceID).Error; err != nil {
			return err
		}
		var pending []store.Version
		if err := tx.Where("identity_id = ? AND status = ?", a.ID, store.VersionPendingReview).Order("id ASC").Find(&pending).Error; err != nil {
			return err
		}
		if len(pending) == 0 {
			return errNoPendingReview
		}

		fieldKeyByID := make(map[uint]string, len(src.Fields))
		for _, f := range src.Fields {
			fieldKeyByID[f.ID] = f.Key
		}

		allIDs := make([]uint, 0, len(pending))
		fieldSet := map[string]bool{}
		latestByField := map[uint]uint{}
		for _, v := range pending {
			allIDs = append(allIDs, v.ID)
			if k := fieldKeyByID[v.FieldID]; k != "" {
				fieldSet[k] = true
			}
			latestByField[v.FieldID] = v.ID
		}
		fieldNames := make([]string, 0, len(fieldSet))
		for k := range fieldSet {
			fieldNames = append(fieldNames, k)
		}
		sort.Strings(fieldNames)

		switch in.Action {
		case "approve":
			fieldIDs := make([]uint, 0, len(latestByField))
			latestIDs := make([]uint, 0, len(latestByField))
			latestSet := make(map[uint]bool, len(latestByField))
			for fid, vid := range latestByField {
				fieldIDs = append(fieldIDs, fid)
				latestIDs = append(latestIDs, vid)
				latestSet[vid] = true
			}
			if err := tx.Model(&store.Version{}).
				Where("identity_id = ? AND field_id IN ? AND current = ?", a.ID, fieldIDs, true).
				Update("current", false).Error; err != nil {
				return err
			}
			var earlierIDs []uint
			for _, vid := range allIDs {
				if !latestSet[vid] {
					earlierIDs = append(earlierIDs, vid)
				}
			}
			if len(earlierIDs) > 0 {
				if err := tx.Model(&store.Version{}).Where("id IN ?", earlierIDs).
					Updates(map[string]any{"status": store.VersionValid, "current": false}).Error; err != nil {
					return err
				}
			}
			if err := tx.Model(&store.Version{}).Where("id IN ?", latestIDs).
				Updates(map[string]any{"status": store.VersionValid, "current": true, "activated_at": now}).Error; err != nil {
				return err
			}
			if err := tx.Model(&store.Identity{}).Where("id = ?", a.ID).Updates(map[string]any{
				"probe_status":     "",
				"probe_checked_at": nil,
				"probe_message":    "",
			}).Error; err != nil {
				return err
			}
			ev = events.Event{
				Type:        events.ValueUpdated,
				At:          now,
				SourceID:    src.ID,
				SourceKey:   src.Key,
				SourceName:  src.Name,
				IdentityID:  a.ID,
				IdentityKey: a.Key,
				Fields:      fieldNames,
				VersionIDs:  allIDs,
				Cause:       events.CauseApprove,
				Detail:      "审核通过",
			}
		case "reject":
			if err := tx.Model(&store.Version{}).Where("id IN ?", allIDs).
				Updates(map[string]any{"status": store.VersionRejected, "reason": "人工驳回"}).Error; err != nil {
				return err
			}
			ev = events.Event{
				Type:        events.ValueRejected,
				At:          now,
				SourceID:    src.ID,
				SourceKey:   src.Key,
				SourceName:  src.Name,
				IdentityID:  a.ID,
				IdentityKey: a.Key,
				Fields:      fieldNames,
				VersionIDs:  allIDs,
				Detail:      "人工驳回",
			}
		}
		reviewed = len(pending)
		return nil
	})
	switch {
	case errors.Is(err, ingest.ErrNotFound):
		writeError(w, http.StatusNotFound, "身份不存在")
		return
	case errors.Is(err, errNoPendingReview):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}

	s.Bus.Publish(ev)
	s.audit(r, identityFrom(r.Context()).actor(), "identity.review", "identity:"+strconv.FormatUint(uint64(id), 10), in.Action)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reviewed": reviewed})
}

// handleListVersions 列出身份某个字段（或全部字段）的版本，按时间倒序分页。
func (s *Server) handleListVersions(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var a store.Identity
	if err := db.First(&a, id).Error; err != nil {
		s.writeFindError(w, r, err, "身份不存在")
		return
	}
	var fields []store.Field
	if err := db.Where("source_id = ?", a.SourceID).Find(&fields).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	byID := map[uint]store.Field{}
	q := db.Where("identity_id = ?", a.ID).Order("id DESC").Limit(100)
	field, matched := r.URL.Query().Get("field"), false
	for _, f := range fields {
		byID[f.ID] = f
		if f.Key == field {
			q, matched = q.Where("field_id = ?", f.ID), true
		}
	}
	// 字段写错时报错，不退回成列出全部字段。
	if field != "" && !matched {
		writeError(w, http.StatusBadRequest, "来源中不存在该字段："+field)
		return
	}
	if v := r.URL.Query().Get("before"); v != "" {
		before, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "before 不合法")
			return
		}
		q = q.Where("id < ?", before)
	}
	var vs []store.Version
	if err := q.Find(&vs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]versionView, 0, len(vs))
	for _, v := range vs {
		view, err := s.viewVersion(v, byID[v.FieldID])
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRevealVersion 返回版本的原值，只限管理员会话，每次都写审计。
func (s *Server) handleRevealVersion(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var v store.Version
	if err := db.First(&v, id).Error; err != nil {
		s.writeFindError(w, r, err, "版本不存在")
		return
	}
	svc, err := s.ingest()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	val, err := svc.Reveal(v)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, identityFrom(r.Context()).actor(), "version.reveal", "version:"+strconv.FormatUint(uint64(v.ID), 10), "")
	writeJSON(w, http.StatusOK, map[string]string{"value": val})
}

// versionAction 执行通过、驳回、回滚这类改版本状态的操作，并写审计。
func (s *Server) versionAction(action string, op func(*ingest.Service, *http.Request, uint) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := idParam(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "ID 不合法")
			return
		}
		svc, err := s.ingest()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		err = op(svc, r, id)
		var st *ingest.StateError
		switch {
		case errors.Is(err, ingest.ErrNotFound):
			writeError(w, http.StatusNotFound, err.Error())
			return
		case errors.As(err, &st):
			writeError(w, http.StatusConflict, st.Error())
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		}
		s.audit(r, identityFrom(r.Context()).actor(), action, "version:"+strconv.FormatUint(uint64(id), 10), "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
