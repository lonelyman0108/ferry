package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

// laneIdentity 是来源下的一个身份：各字段的当前值（敏感字段打码）、待审核数，以及每条推送规则推给它的最近一次任务。
type laneIdentity struct {
	identityView
	Pushes []identityPushView `json:"pushes"`
}

// laneBinding 是来源的一条推送规则，带目的地名称和推送状态（口径同流向图的连线）。
type laneBinding struct {
	flowBinding
	DestinationName string `json:"destination_name"`
	DestinationKind string `json:"destination_kind"`
}

// laneView 是来源详情一次取回的全部内容：来源状态、身份与当前值、推送规则、覆盖它的设备、活跃批次、和它有关的待处理、最近记录。
type laneView struct {
	Source             overviewSource    `json:"source"`
	Origin             *sourceOriginView `json:"origin,omitempty"`
	Review             string            `json:"review"`
	Probe              bool              `json:"probe"`
	ProbeIntervalHours int               `json:"probe_interval_hours"`
	IdentityField      string            `json:"identity_field"`
	Identities         []laneIdentity    `json:"identities"`
	Bindings           []laneBinding     `json:"bindings"`
	Devices            []flowDevice      `json:"devices"`
	Batches            []batchView       `json:"batches"`
	Items              []attentionItem   `json:"items"`
	Recent             []activityItem    `json:"recent"`
}

const laneRecent = 10

func subscriptionCoversKey(m store.Subscription, sourceKey string) bool {
	if m.AllSources {
		return true
	}
	var keys []string
	if json.Unmarshal([]byte(m.SourceKeys), &keys) != nil {
		return false
	}
	for _, k := range keys {
		if k == sourceKey {
			return true
		}
	}
	return false
}

// handleSourceLane 按单个 source_id 定向查询来源整条链路状态，避免全库扫描与 N+1 查询。
func (s *Server) handleSourceLane(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	ctx := r.Context()
	db := s.store().DB.WithContext(ctx)
	now := s.now()

	src, err := source.Load(ctx, s.store().DB, id)
	if err != nil {
		if errors.Is(err, source.ErrNotFound) {
			writeError(w, http.StatusNotFound, "来源不存在")
			return
		}
		s.internalError(w, r, err)
		return
	}

	fieldByID := make(map[uint]store.Field, len(src.Fields))
	for _, f := range src.Fields {
		fieldByID[f.ID] = f
	}

	var idents []store.Identity
	if err := db.Where("source_id = ?", src.ID).Order("last_seen_at DESC").Find(&idents).Error; err != nil {
		s.internalError(w, r, err)
		return
	}

	var versions []store.Version
	if err := db.Where("source_id = ? AND (current = ? OR status = ? OR (status = ? AND created_at >= ?))",
		src.ID, true, store.VersionPendingReview, store.VersionRejected, now.Add(-overviewWindow)).
		Order("id DESC").Find(&versions).Error; err != nil {
		s.internalError(w, r, err)
		return
	}

	var bindings []store.Binding
	if err := db.Where("source_id = ?", src.ID).Order("id").Find(&bindings).Error; err != nil {
		s.internalError(w, r, err)
		return
	}

	destByID := map[uint]store.Destination{}
	latest := map[pushKey]store.PushJob{}
	if len(bindings) > 0 {
		bindingIDs := make([]uint, 0, len(bindings))
		destSet := map[uint]bool{}
		destIDs := make([]uint, 0, len(bindings))
		for _, b := range bindings {
			bindingIDs = append(bindingIDs, b.ID)
			if !destSet[b.DestinationID] {
				destSet[b.DestinationID] = true
				destIDs = append(destIDs, b.DestinationID)
			}
		}
		var dests []store.Destination
		if err := db.Where("id IN ?", destIDs).Find(&dests).Error; err != nil {
			s.internalError(w, r, err)
			return
		}
		for _, d := range dests {
			destByID[d.ID] = d
		}
		if latest, err = latestPushes(db, bindingIDs); err != nil {
			s.internalError(w, r, err)
			return
		}
	}

	var subs []store.Subscription
	if err := db.Order("id").Find(&subs).Error; err != nil {
		s.internalError(w, r, err)
		return
	}

	var activeBatches []store.Batch
	if err := db.Where("source_id = ? AND status IN ?", src.ID, []string{store.BatchCollecting, store.BatchProcessing}).
		Order("id DESC").Find(&activeBatches).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	var batchVers []store.Version
	if len(activeBatches) > 0 {
		batchIDs := make([]uint, 0, len(activeBatches))
		for _, b := range activeBatches {
			batchIDs = append(batchIDs, b.ID)
		}
		if err := db.Where("batch_id IN ? AND status <> ?", batchIDs, store.VersionRejected).Order("id").Find(&batchVers).Error; err != nil {
			s.internalError(w, r, err)
			return
		}
	}

	repoMap := map[uint]store.Repo{}
	if src.OriginRepoID != nil {
		var repo store.Repo
		if err := db.First(&repo, *src.OriginRepoID).Error; err == nil {
			repoMap[repo.ID] = repo
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			s.internalError(w, r, err)
			return
		}
	}

	srcStats := overviewSource{
		ID:         src.ID,
		Key:        src.Key,
		Name:       src.Name,
		Enabled:    src.Enabled,
		Identities: len(idents),
		Bindings:   len(bindings),
	}

	identKey := make(map[uint]string, len(idents))
	items := []attentionItem{}
	for _, a := range idents {
		identKey[a.ID] = a.Key
		if srcStats.LastSeenAt == nil || a.LastSeenAt.After(*srcStats.LastSeenAt) {
			t := a.LastSeenAt
			srcStats.LastSeenAt = &t
		}
		if a.ProbeStatus == store.ProbeStatusInvalid {
			srcStats.Invalid++
			if src.Enabled {
				identID := a.ID
				it := makeSourceAttentionItem(itemInvalid, src, &identID, identKey)
				it.Error = a.ProbeMessage
				if a.ProbeCheckedAt != nil {
					t := *a.ProbeCheckedAt
					it.At = &t
				} else {
					t := a.LastSeenAt
					it.At = &t
				}
				items = append(items, it)
			}
		}
	}

	type identFieldKey struct{ identID, fieldID uint }
	curVerByIF := map[identFieldKey]store.Version{}
	pendingByIF := map[identFieldKey]int64{}
	pendingByIdent := map[uint]int64{}
	expiresByIdent := map[uint]*time.Time{}

	for _, v := range versions {
		f := fieldByID[v.FieldID]
		if v.Current && v.IdentityID != nil {
			k := identFieldKey{identID: *v.IdentityID, fieldID: v.FieldID}
			if _, exists := curVerByIF[k]; !exists {
				curVerByIF[k] = v
			}
			if v.ExpiresAt != nil {
				if e := expiresByIdent[*v.IdentityID]; e == nil || v.ExpiresAt.Before(*e) {
					expiresByIdent[*v.IdentityID] = v.ExpiresAt
				}
			}
		}
		if v.Status == store.VersionPendingReview {
			srcStats.PendingReview++
			if v.IdentityID != nil {
				pendingByIF[identFieldKey{identID: *v.IdentityID, fieldID: v.FieldID}]++
				pendingByIdent[*v.IdentityID]++
			}
			if src.Enabled {
				it := makeSourceAttentionItem(itemPendingReview, src, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID = f.Key, fieldLabel(f), v.ID
				at := v.CreatedAt
				it.At = &at
				vv, err := s.viewVersion(v, f)
				if err != nil {
					s.internalError(w, r, err)
					return
				}
				it.Value, it.Masked = vv.Value, vv.Masked
				items = append(items, it)
			}
		}
		if v.Status == store.VersionRejected {
			srcStats.Rejected++
			if src.Enabled {
				it := makeSourceAttentionItem(itemRejected, src, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID = f.Key, fieldLabel(f), v.ID
				it.Error = v.Reason
				at := v.CreatedAt
				it.At = &at
				items = append(items, it)
			}
		}
		if v.Current && v.ExpiresAt != nil {
			if srcStats.ExpiresAt == nil || v.ExpiresAt.Before(*srcStats.ExpiresAt) {
				srcStats.ExpiresAt = v.ExpiresAt
			}
			kind := classifyExpiry(v.ExpiresAt, now)
			switch kind {
			case itemExpired:
				srcStats.Expired++
			case itemExpiring:
				srcStats.Expiring++
			}
			if kind != "" && src.Enabled {
				it := makeSourceAttentionItem(kind, src, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID, it.At = f.Key, fieldLabel(f), v.ID, v.ExpiresAt
				items = append(items, it)
			}
		}
	}

	byBinding := map[uint][]store.PushJob{}
	for _, j := range latest {
		byBinding[j.BindingID] = append(byBinding[j.BindingID], j)
	}
	laneBindings := make([]laneBinding, 0, len(bindings))
	activeBindings := map[uint]store.Binding{}
	for _, b := range bindings {
		d := destByID[b.DestinationID]
		fb := flowBinding{
			ID:            b.ID,
			SourceID:      b.SourceID,
			DestinationID: b.DestinationID,
			Mode:          b.Mode,
			Enabled:       b.Enabled && d.Enabled,
		}
		if fb.Enabled {
			activeBindings[b.ID] = b
			for _, j := range byBinding[b.ID] {
				at := jobTime(j)
				if fb.LastAt == nil || at.After(*fb.LastAt) {
					fb.LastAt = &at
				}
				if st := pushState(j); pushRank[st] > pushRank[fb.State] {
					fb.State, fb.PushID, fb.LastError = st, j.ID, j.LastError
				}
			}
			if fb.State == "" {
				fb.State = pushNone
			}
		}
		laneBindings = append(laneBindings, laneBinding{
			flowBinding:     fb,
			DestinationName: d.Name,
			DestinationKind: d.Kind,
		})
	}
	for _, j := range latest {
		b, ok := activeBindings[j.BindingID]
		if !ok {
			continue
		}
		kind := ""
		switch pushState(j) {
		case store.PushFailed:
			srcStats.PushFailed++
			kind = itemPushFailed
		case pushRetrying:
			srcStats.PushRetrying++
			kind = itemPushRetrying
		}
		if kind != "" && src.Enabled {
			d := destByID[b.DestinationID]
			it := makeSourceAttentionItem(kind, src, j.IdentityID, identKey)
			it.PushID, it.BindingID, it.DestinationID, it.DestinationName = j.ID, b.ID, d.ID, d.Name
			it.Error, it.Attempts = j.LastError, j.Attempts
			at := jobTime(j)
			it.At = &at
			items = append(items, it)
		}
	}

	origin := buildOriginView(src, repoMap)
	if src.Enabled && origin != nil && origin.RepoID != nil && origin.LatestVersion > src.OriginVersion {
		if repo, ok := repoMap[*origin.RepoID]; ok && repo.Enabled {
			it := makeSourceAttentionItem(itemRepoUpdate, src, nil, identKey)
			it.RepoID, it.RepoName = repo.ID, repo.Name
			it.CurrentVersion, it.LatestVersion = src.OriginVersion, origin.LatestVersion
			it.At = repo.LastFetchedAt
			items = append(items, it)
		}
	}
	sortAttentionItems(items)

	laneIdents := make([]laneIdentity, 0, len(idents))
	for _, a := range idents {
		iv := identityView{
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
			Pending:        pendingByIdent[a.ID],
			ExpiresAt:      expiresByIdent[a.ID],
			Fields:         make([]identityField, 0, len(src.Fields)),
		}
		for _, f := range src.Fields {
			k := identFieldKey{identID: a.ID, fieldID: f.ID}
			af := identityField{
				Key:       f.Key,
				Name:      f.Name,
				Sensitive: f.Sensitive,
				Pending:   pendingByIF[k],
			}
			if cur, ok := curVerByIF[k]; ok {
				vv, err := s.viewVersion(cur, f)
				if err != nil {
					s.internalError(w, r, err)
					return
				}
				af.Current = &vv
			}
			iv.Fields = append(iv.Fields, af)
		}

		pushes := make([]identityPushView, 0, len(bindings))
		worstPush := ""
		for _, b := range bindings {
			d := destByID[b.DestinationID]
			pv := identityPushView{
				BindingID:       b.ID,
				DestinationID:   d.ID,
				DestinationName: d.Name,
				DestinationKind: d.Kind,
				Mode:            b.Mode,
				Enabled:         b.Enabled && d.Enabled,
			}
			if j, ok := latest[keyFor(b, a.ID)]; ok {
				v := viewPush(j)
				pv.Last = &v
				if pv.Enabled {
					st := pushState(j)
					if pushRank[st] > pushRank[worstPush] {
						worstPush = st
					}
					if j.Status == store.PushSuccess && j.FinishedAt != nil && (iv.PushedAt == nil || j.FinishedAt.After(*iv.PushedAt)) {
						iv.PushedAt = j.FinishedAt
					}
				}
			} else if pv.Enabled && pushRank[pushNone] > pushRank[worstPush] {
				worstPush = pushNone
			}
			pushes = append(pushes, pv)
		}
		iv.PushStatus = worstPush
		laneIdents = append(laneIdents, laneIdentity{identityView: iv, Pushes: pushes})
	}

	subNameByID := make(map[uint]string, len(subs))
	devices := []flowDevice{}
	for _, m := range subs {
		subNameByID[m.ID] = m.Name
		if !subscriptionCoversKey(m, src.Key) {
			continue
		}
		d := flowDevice{
			ID:            m.ID,
			Name:          m.Name,
			Client:        m.Client,
			TransportMode: m.TransportMode,
			SourceIDs:     []uint{src.ID},
			LastSeenAt:    laterOf(m.LastFetchedAt, m.TransportLastAt),
			Outdated:      m.FileMitmHash != "" && m.MitmHash != "" && m.FileMitmHash != m.MitmHash,
		}
		switch {
		case d.LastSeenAt != nil:
			d.Status = subConnected
		case m.FileFetchedAt != nil:
			d.Status = subInstalled
		default:
			d.Status = subNotInstalled
		}
		devices = append(devices, d)
	}

	batches, err := s.buildBatchViews(activeBatches, batchVers, map[uint]store.Source{src.ID: src}, subNameByID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	recent, err := s.activity(ctx, activityFilter{SourceID: src.ID, Before: now.Add(time.Minute), Limit: laneRecent})
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	out := laneView{
		Source:             srcStats,
		Origin:             origin,
		Review:             src.ReviewMode,
		Probe:              src.Probe != "",
		ProbeIntervalHours: src.ProbeIntervalHours,
		IdentityField:      src.IdentityField,
		Identities:         laneIdents,
		Bindings:           laneBindings,
		Devices:            devices,
		Batches:            batches,
		Items:              items,
		Recent:             recent,
	}
	writeJSON(w, http.StatusOK, out)
}
