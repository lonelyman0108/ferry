package server

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/store"
)

// 记录的类型：回传（一个批次）、审核、推送、通知。
const (
	activitySync   = "sync"
	activityReview = "review"
	activityPush   = "push"
	activityNotify = "notify"

	activityTypeIngest = "ingest"
	activityPage       = 50
)

// activityItem 是记录页时间线上的一条。Outcome 取 success、warning、failure，或空（中性）。
type activityItem struct {
	Kind            string    `json:"kind"`
	At              time.Time `json:"at"`
	Outcome         string    `json:"outcome"`
	Title           string    `json:"title"`
	Detail          string    `json:"detail,omitempty"`
	SourceID        uint      `json:"source_id,omitempty"`
	SourceName      string    `json:"source_name,omitempty"`
	IdentityID      uint      `json:"identity_id,omitempty"`
	IdentityKey     string    `json:"identity_key,omitempty"`
	DeviceID        uint      `json:"device_id,omitempty"`
	DeviceName      string    `json:"device_name,omitempty"`
	DestinationID   uint      `json:"destination_id,omitempty"`
	DestinationName string    `json:"destination_name,omitempty"`
	BatchID         uint      `json:"batch_id,omitempty"`
	PushID          uint      `json:"push_id,omitempty"`

	seqID uint
}

type activityPageView struct {
	Items []activityItem `json:"items"`
	// Next 是下一页的 before 时间戳参数；没有更多时为空。
	Next *time.Time `json:"next"`
	// NextCursor 是包含同时间戳去重边界的复合游标，可作为 before 或 cursor 传入。
	NextCursor string `json:"next_cursor,omitempty"`
}

// activityFilter 是记录的筛选条件：类型、来源、目的地、仅看问题与翻页游标。
type activityFilter struct {
	Type          string
	SourceID      uint
	DestinationID uint
	Problems      bool
	Before        time.Time
	HasCursor     bool
	CursorKind    string
	CursorID      uint
	Limit         int
}

func activityKindRank(kind string) int {
	switch kind {
	case activitySync:
		return 4
	case activityPush:
		return 3
	case activityReview:
		return 2
	case activityNotify:
		return 1
	default:
		return 0
	}
}

func activityComesBefore(a, b activityItem) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	if ra, rb := activityKindRank(a.Kind), activityKindRank(b.Kind); ra != rb {
		return ra > rb
	}
	return a.seqID > b.seqID
}

func formatActivityCursor(it activityItem) string {
	return it.At.UTC().Format(time.RFC3339Nano) + "|" + it.Kind + "|" + strconv.FormatUint(uint64(it.seqID), 10)
}

func parseActivityCursor(raw string) (t time.Time, kind string, id uint, isComposite bool, err error) {
	if strings.Contains(raw, "|") {
		parts := strings.Split(raw, "|")
		if len(parts) != 3 {
			return time.Time{}, "", 0, false, fmt.Errorf("cursor 不合法")
		}
		t, err = time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return time.Time{}, "", 0, false, err
		}
		kind = parts[1]
		if activityKindRank(kind) == 0 {
			return time.Time{}, "", 0, false, fmt.Errorf("cursor 类型不合法")
		}
		n, perr := strconv.ParseUint(parts[2], 10, 64)
		if perr != nil {
			return time.Time{}, "", 0, false, perr
		}
		return t, kind, uint(n), true, nil
	}
	t, err = time.Parse(time.RFC3339Nano, raw)
	return t, "", 0, false, err
}

func applyActivityTimeCursor(q *gorm.DB, col string, kind string, f activityFilter) *gorm.DB {
	if !f.HasCursor {
		return q.Where(col+" < ?", f.Before)
	}
	kr, cr := activityKindRank(kind), activityKindRank(f.CursorKind)
	switch {
	case kr > cr:
		return q.Where(col+" < ?", f.Before)
	case kr == cr:
		return q.Where("("+col+" < ? OR ("+col+" = ? AND id < ?))", f.Before, f.Before, f.CursorID)
	default:
		return q.Where(col+" <= ?", f.Before)
	}
}

func itemAfterCursor(it activityItem, f activityFilter) bool {
	if !f.HasCursor {
		return it.At.Before(f.Before)
	}
	if it.At.Before(f.Before) {
		return true
	}
	if it.At.After(f.Before) {
		return false
	}
	kr, cr := activityKindRank(it.Kind), activityKindRank(f.CursorKind)
	if kr != cr {
		return kr < cr
	}
	return it.seqID < f.CursorID
}

// handleActivity 列出记录时间线：回传、审核、推送、通知按时间倒序合在一起，每页 50 条。
// 参数：type（ingest/review/push/notify）、source（来源 ID）、destination（目的地 ID）、result=problem、before/cursor（翻页游标）。
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := activityFilter{Limit: activityPage, Before: s.now().Add(time.Minute)}
	switch t := q.Get("type"); t {
	case "":
	case activityTypeIngest, activitySync:
		f.Type = activityTypeIngest
	case activityReview, activityPush, activityNotify:
		f.Type = t
	default:
		writeError(w, http.StatusBadRequest, "type 仅允许为 ingest、review、push 或 notify")
		return
	}
	if v := q.Get("source"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n == 0 {
			writeError(w, http.StatusBadRequest, "source 不合法")
			return
		}
		f.SourceID = uint(n)
	}
	if v := q.Get("destination"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n == 0 {
			writeError(w, http.StatusBadRequest, "destination 不合法")
			return
		}
		f.DestinationID = uint(n)
	}
	switch q.Get("result") {
	case "":
	case "problem":
		f.Problems = true
	default:
		writeError(w, http.StatusBadRequest, "result 仅允许为 problem")
		return
	}
	rawCursor := q.Get("cursor")
	if rawCursor == "" {
		rawCursor = q.Get("before")
	}
	if rawCursor != "" {
		t, kind, id, composite, err := parseActivityCursor(rawCursor)
		if err != nil {
			writeError(w, http.StatusBadRequest, "before 不合法")
			return
		}
		f.Before = t
		f.HasCursor = composite
		f.CursorKind = kind
		f.CursorID = id
	}
	items, hasMore, err := s.activityPage(r.Context(), f)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := activityPageView{Items: items}
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		t := last.At
		out.Next = &t
		out.NextCursor = formatActivityCursor(last)
	}
	writeJSON(w, http.StatusOK, out)
}

func (n entityNames) withIdentity(it *activityItem, id *uint) {
	if id != nil {
		it.IdentityID = *id
		if a, ok := n.identities[*id]; ok {
			it.IdentityKey = a.Key
		}
	}
}

// activity 返回最多 f.Limit 条记录（供来源链路等内部调用方复用）。
func (s *Server) activity(ctx context.Context, f activityFilter) ([]activityItem, error) {
	items, _, err := s.activityPage(ctx, f)
	return items, err
}

// activityPage 从各关联表按 SQL 下推条件各取最多 Limit+1 条，合并排序后截取前 Limit 条并返回是否还有下一页。
func (s *Server) activityPage(ctx context.Context, f activityFilter) ([]activityItem, bool, error) {
	db := s.store().DB.WithContext(ctx)
	names, err := loadEntityNames(db)
	if err != nil {
		return nil, false, err
	}

	wantIngest := (f.Type == "" || f.Type == activityTypeIngest) && f.DestinationID == 0
	wantPush := f.Type == "" || f.Type == activityPush
	wantReview := (f.Type == "" || f.Type == activityReview) && f.DestinationID == 0
	wantNotify := (f.Type == "" || f.Type == activityNotify) && f.SourceID == 0 && f.DestinationID == 0

	pf := f
	pf.Limit = f.Limit + 1

	var out []activityItem
	if wantIngest {
		items, err := activityBatches(db, names, pf)
		if err != nil {
			return nil, false, err
		}
		out = append(out, items...)
	}
	if wantPush {
		items, err := activityPushes(db, names, pf)
		if err != nil {
			return nil, false, err
		}
		out = append(out, items...)
	}
	if wantReview || wantNotify {
		items, err := activityAudits(db, names, pf, wantReview, wantNotify)
		if err != nil {
			return nil, false, err
		}
		out = append(out, items...)
	}

	kept := out[:0]
	for _, it := range out {
		if !itemAfterCursor(it, f) {
			continue
		}
		if f.Problems && it.Outcome != outcomeFailure && it.Outcome != outcomeWarning {
			continue
		}
		kept = append(kept, it)
	}
	out = kept

	sort.SliceStable(out, func(i, j int) bool { return activityComesBefore(out[i], out[j]) })
	hasMore := len(out) > f.Limit
	if hasMore {
		out = out[:f.Limit]
	}
	if out == nil {
		out = []activityItem{}
	}
	return out, hasMore, nil
}

// activityBatches 把每个批次记成一次回传：收到几个新值、几个待审核、哪些被驳回。没有产生任何版本的已结束批次在 SQL 层排除。
func activityBatches(db *gorm.DB, n entityNames, f activityFilter) ([]activityItem, error) {
	q := applyActivityTimeCursor(db.Model(&store.Batch{}), "created_at", activitySync, f).
		Order("created_at DESC, id DESC").Limit(f.Limit)
	if f.SourceID != 0 {
		q = q.Where("source_id = ?", f.SourceID)
	}
	if f.Problems {
		problemBatches := db.Model(&store.Version{}).
			Select("DISTINCT batch_id").
			Where("status IN ?", []string{store.VersionRejected, store.VersionPendingReview})
		if f.SourceID != 0 {
			problemBatches = problemBatches.Where("source_id = ?", f.SourceID)
		}
		q = q.Where("id IN (?)", problemBatches)
	} else {
		nonEmpty := db.Model(&store.Version{}).Select("DISTINCT batch_id")
		if f.SourceID != 0 {
			nonEmpty = nonEmpty.Where("source_id = ?", f.SourceID)
		}
		q = q.Where("(status IN ? OR id IN (?))", []string{store.BatchCollecting, store.BatchProcessing}, nonEmpty)
	}
	var batches []store.Batch
	if err := q.Find(&batches).Error; err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(batches))
	for _, b := range batches {
		ids = append(ids, b.ID)
	}
	var versions []store.Version
	if err := db.Select("id", "batch_id", "field_id", "status", "reason").Where("batch_id IN ?", ids).Order("id").Find(&versions).Error; err != nil {
		return nil, err
	}
	byBatch := map[uint][]store.Version{}
	for _, v := range versions {
		byBatch[v.BatchID] = append(byBatch[v.BatchID], v)
	}
	var out []activityItem
	for _, b := range batches {
		vs := byBatch[b.ID]
		if len(vs) == 0 && b.Status != store.BatchCollecting && b.Status != store.BatchProcessing {
			continue
		}
		it := activityItem{
			Kind:       activitySync,
			At:         b.CreatedAt,
			Title:      "回传",
			SourceID:   b.SourceID,
			SourceName: n.sourceByID[b.SourceID],
			DeviceID:   b.SubscriptionID,
			DeviceName: n.subs[b.SubscriptionID],
			BatchID:    b.ID,
			seqID:      b.ID,
		}
		n.withIdentity(&it, b.IdentityID)
		var fresh, review, rejected []string
		for _, v := range vs {
			label := fieldLabel(n.fields[v.FieldID])
			switch v.Status {
			case store.VersionPendingReview:
				review = append(review, label)
			case store.VersionRejected:
				if v.Reason != "" {
					label += "（" + v.Reason + "）"
				}
				rejected = append(rejected, label)
			default:
				fresh = append(fresh, label)
			}
		}
		var parts []string
		if b.Status == store.BatchCollecting || b.Status == store.BatchProcessing {
			parts = append(parts, "收集中，等待其余字段回传")
		}
		if len(fresh) > 0 {
			parts = append(parts, fmt.Sprintf("%d 个新值：%s", len(fresh), strings.Join(fresh, "、")))
		}
		if len(review) > 0 {
			parts = append(parts, fmt.Sprintf("%d 个待审核：%s", len(review), strings.Join(review, "、")))
		}
		if len(rejected) > 0 {
			parts = append(parts, "已驳回："+strings.Join(rejected, "、"))
		}
		it.Detail = strings.Join(parts, "；")
		switch {
		case len(rejected) > 0 && len(fresh)+len(review) == 0:
			it.Outcome = outcomeFailure
		case len(rejected) > 0 || len(review) > 0:
			it.Outcome = outcomeWarning
		case b.Status != store.BatchCollecting && b.Status != store.BatchProcessing:
			it.Outcome = outcomeSuccess
		}
		out = append(out, it)
	}
	return out, nil
}

// activityPushes 列出推送任务，支持来源、目的地与仅看问题的 SQL 层筛选。
func activityPushes(db *gorm.DB, n entityNames, f activityFilter) ([]activityItem, error) {
	q := applyActivityTimeCursor(db.Model(&store.PushJob{}), "created_at", activityPush, f).
		Order("created_at DESC, id DESC").Limit(f.Limit)
	if f.SourceID != 0 || f.DestinationID != 0 {
		var ids []uint
		for id, b := range n.bindings {
			if f.SourceID != 0 && b.SourceID != f.SourceID {
				continue
			}
			if f.DestinationID != 0 && b.DestinationID != f.DestinationID {
				continue
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			return nil, nil
		}
		q = q.Where("binding_id IN ?", ids)
	}
	if f.Problems {
		q = q.Where("(status = ? OR (status = ? AND last_error <> ?))", store.PushFailed, store.PushQueued, "")
	}
	var jobs []store.PushJob
	if err := q.Find(&jobs).Error; err != nil {
		return nil, err
	}
	out := make([]activityItem, 0, len(jobs))
	for _, j := range jobs {
		b, hasBinding := n.bindings[j.BindingID]
		destName := n.dests[b.DestinationID]
		title := "推送到 " + destName
		switch {
		case !hasBinding:
			title = "推送（规则已删除）"
		case destName == "":
			title = "推送（目的地已删除）"
		}
		it := activityItem{
			Kind:            activityPush,
			At:              j.CreatedAt,
			Title:           title,
			SourceID:        b.SourceID,
			SourceName:      n.sourceByID[b.SourceID],
			DestinationID:   b.DestinationID,
			DestinationName: destName,
			PushID:          j.ID,
			seqID:           j.ID,
		}
		n.withIdentity(&it, j.IdentityID)
		switch pushState(j) {
		case store.PushSuccess:
			it.Outcome, it.Detail = outcomeSuccess, j.Detail
		case store.PushFailed:
			it.Outcome, it.Detail = outcomeFailure, fmt.Sprintf("%s · 已尝试 %d 次", j.LastError, j.Attempts)
		case pushRetrying:
			it.Outcome, it.Detail = outcomeWarning, fmt.Sprintf("%s · 等待重试", j.LastError)
		case store.PushSkipped:
			it.Detail = "已跳过：" + j.LastError
		default:
			it.Detail = "排队中"
		}
		out = append(out, it)
	}
	return out, nil
}

// activityAudits 取审核（单条版本与批量身份审核）和通知发送两类审计记录，SQL 层下推问题筛选，按来源筛选时分批补齐。
func activityAudits(db *gorm.DB, n entityNames, f activityFilter, wantReview, wantNotify bool) ([]activityItem, error) {
	reviewActions := []string{"version.approve", "version.reject", "version.activate", "identity.review"}
	baseQuery := func(q *gorm.DB) *gorm.DB {
		switch {
		case wantReview && wantNotify:
			if f.Problems {
				return q.Where("(action = ? OR (action = ? AND detail = ?) OR (action LIKE ? AND detail <> ?))",
					"version.reject", "identity.review", "reject", notifyPrefix+"%", "ok")
			}
			return q.Where("(action IN ? OR action LIKE ?)", reviewActions, notifyPrefix+"%")
		case wantReview:
			if f.Problems {
				return q.Where("(action = ? OR (action = ? AND detail = ?))", "version.reject", "identity.review", "reject")
			}
			return q.Where("action IN ?", reviewActions)
		default:
			if f.Problems {
				return q.Where("action LIKE ? AND detail <> ?", notifyPrefix+"%", "ok")
			}
			return q.Where("action LIKE ?", notifyPrefix+"%")
		}
	}

	var out []activityItem
	chunkSize := f.Limit
	if f.SourceID != 0 && chunkSize < 100 {
		chunkSize = 100
	}
	curAt := f.Before
	curID := f.CursorID
	hasCursor := f.HasCursor
	firstPage := true

	for len(out) < f.Limit {
		q := baseQuery(db.Model(&store.AuditLog{})).Order("at DESC, id DESC").Limit(chunkSize)
		if firstPage {
			switch {
			case !hasCursor:
				q = q.Where("at < ?", curAt)
			case wantReview && !wantNotify:
				q = applyActivityTimeCursor(q, "at", activityReview, f)
			case !wantReview && wantNotify:
				q = applyActivityTimeCursor(q, "at", activityNotify, f)
			case f.CursorKind == activityNotify:
				q = q.Where("(at < ? OR (at = ? AND id < ?))", curAt, curAt, curID)
			default:
				q = q.Where("at <= ?", curAt)
			}
			firstPage = false
		} else {
			q = q.Where("(at < ? OR (at = ? AND id < ?))", curAt, curAt, curID)
		}

		var logs []store.AuditLog
		if err := q.Find(&logs).Error; err != nil {
			return nil, err
		}
		if len(logs) == 0 {
			break
		}

		var vids []uint
		for _, a := range logs {
			if id, ok := idOf(a.Target, "version:"); ok {
				vids = append(vids, id)
			}
		}
		versions := map[uint]store.Version{}
		if len(vids) > 0 {
			var vs []store.Version
			if err := db.Select("id", "source_id", "identity_id", "field_id").Where("id IN ?", vids).Find(&vs).Error; err != nil {
				return nil, err
			}
			for _, v := range vs {
				versions[v.ID] = v
			}
		}

		for _, a := range logs {
			if strings.HasPrefix(a.Action, notifyPrefix) {
				if !wantNotify {
					continue
				}
				it := activityItem{
					Kind:    activityNotify,
					At:      a.At,
					Outcome: outcomeOf(a),
					Title:   kindOf(a.Action).label,
					seqID:   a.ID,
				}
				it.Detail, _ = strings.CutPrefix(a.Target, "channel:")
				if a.Detail != "ok" && a.Detail != "" {
					it.Detail += " · " + a.Detail
				}
				if !itemAfterCursor(it, f) {
					continue
				}
				out = append(out, it)
				continue
			}

			if !wantReview {
				continue
			}
			if a.Action == "identity.review" {
				identID, ok := idOf(a.Target, "identity:")
				ident, exists := n.identities[identID]
				if f.SourceID != 0 && (!ok || !exists || ident.SourceID != f.SourceID) {
					continue
				}
				it := activityItem{
					Kind:    activityReview,
					At:      a.At,
					Title:   kindOf(a.Action).label,
					Outcome: outcomeOf(a),
					seqID:   a.ID,
				}
				if ok && exists {
					it.SourceID = ident.SourceID
					it.SourceName = n.sourceByID[ident.SourceID]
					it.IdentityID = ident.ID
					it.IdentityKey = ident.Key
				}
				switch a.Detail {
				case "approve":
					it.Detail = "全部审核通过"
				case "reject":
					it.Detail = "全部驳回"
				default:
					it.Detail = a.Detail
				}
				if !itemAfterCursor(it, f) {
					continue
				}
				out = append(out, it)
				continue
			}

			id, _ := idOf(a.Target, "version:")
			v, ok := versions[id]
			if f.SourceID != 0 && (!ok || v.SourceID != f.SourceID) {
				continue
			}
			it := activityItem{
				Kind:  activityReview,
				At:    a.At,
				Title: kindOf(a.Action).label,
				seqID: a.ID,
			}
			if ok {
				it.SourceID, it.SourceName, it.Detail = v.SourceID, n.sourceByID[v.SourceID], fieldLabel(n.fields[v.FieldID])
				n.withIdentity(&it, v.IdentityID)
			} else {
				it.Detail = "该值已清理"
			}
			switch a.Action {
			case "version.approve":
				it.Outcome = outcomeSuccess
			case "version.reject":
				it.Outcome = outcomeWarning
			}
			if !itemAfterCursor(it, f) {
				continue
			}
			out = append(out, it)
		}

		if len(logs) < chunkSize {
			break
		}
		last := logs[len(logs)-1]
		curAt = last.At
		curID = last.ID
	}

	return out, nil
}
