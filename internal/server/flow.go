package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

// flowDevice 是流向图左列的一台设备，也就是一个订阅。SourceIDs 是它覆盖的来源（含停用的）。
type flowDevice struct {
	ID            uint       `json:"id"`
	Name          string     `json:"name"`
	Client        string     `json:"client"`
	Status        string     `json:"status"`
	Outdated      bool       `json:"outdated"`
	LastSeenAt    *time.Time `json:"last_seen_at"`
	TransportMode string     `json:"transport_mode"`
	SourceIDs     []uint     `json:"source_ids"`
}

// flowDestination 是流向图右列的一个目的地。State 是推到它的各条启用的推送规则里最严重的推送状态，
// 没有可用的推送规则时为空。LastAt 是最近一次推送的时间。
type flowDestination struct {
	ID        uint       `json:"id"`
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Enabled   bool       `json:"enabled"`
	Bindings  int        `json:"bindings"`
	State     string     `json:"state"`
	LastError string     `json:"last_error,omitempty"`
	LastAt    *time.Time `json:"last_at"`
}

// flowBinding 是来源到目的地的一条连线，即一条推送规则。State 是这条规则下各身份最近一次任务里最严重的状态；
// PushID 是那次任务，失败时用它重试。
type flowBinding struct {
	ID            uint       `json:"id"`
	SourceID      uint       `json:"source_id"`
	DestinationID uint       `json:"destination_id"`
	Mode          string     `json:"mode"`
	Enabled       bool       `json:"enabled"`
	State         string     `json:"state"`
	PushID        uint       `json:"push_id,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	LastAt        *time.Time `json:"last_at"`
}

// flowView 是一次统一快照返回的总览数据：流向图节点连线、待处理汇总计数、收件箱条目与各类对象计数。
type flowView struct {
	WindowDays   int               `json:"window_days"`
	Attention    overviewAttention `json:"attention"`
	Counts       overviewCounts    `json:"counts"`
	Items        []attentionItem   `json:"items"`
	Sources      []overviewSource  `json:"sources"`
	Devices      []flowDevice      `json:"devices"`
	Destinations []flowDestination `json:"destinations"`
	Bindings     []flowBinding     `json:"bindings"`
}

// flowSnapshot 是单次读取全部核心表得到的内存快照，供 flow 与 overview 共用。
type flowSnapshot struct {
	now      time.Time
	sources  []store.Source
	idents   []store.Identity
	versions []store.Version
	batches  []store.Batch
	subs     []store.Subscription
	dests    []store.Destination
	bindings []store.Binding
	latest   map[pushKey]store.PushJob
	repos    []store.Repo
	chans    []store.Channel
	rules    []store.NotifyRule
}

// loadFlowSnapshot 每张核心表只查一次，消除 /flow 与 /overview 的重复全表扫描。
func (s *Server) loadFlowSnapshot(ctx context.Context) (flowSnapshot, error) {
	db := s.store().DB.WithContext(ctx)
	now := s.now()
	snap := flowSnapshot{now: now}

	var err error
	if snap.sources, err = source.LoadAll(ctx, s.store().DB); err != nil {
		return snap, err
	}
	if err = db.Find(&snap.idents).Error; err != nil {
		return snap, err
	}
	if err = db.Where("status = ? OR (current = ? AND expires_at IS NOT NULL) OR (status = ? AND created_at >= ?)",
		store.VersionPendingReview, true, store.VersionRejected, now.Add(-overviewWindow)).
		Order("id DESC").Find(&snap.versions).Error; err != nil {
		return snap, err
	}
	if err = db.Where("status IN ?", []string{store.BatchCollecting, store.BatchProcessing}).
		Order("id DESC").Find(&snap.batches).Error; err != nil {
		return snap, err
	}
	if err = db.Order("id").Find(&snap.subs).Error; err != nil {
		return snap, err
	}
	if err = db.Order("id").Find(&snap.dests).Error; err != nil {
		return snap, err
	}
	if err = db.Order("id").Find(&snap.bindings).Error; err != nil {
		return snap, err
	}
	if snap.latest, err = latestPushes(db, nil); err != nil {
		return snap, err
	}
	if err = db.Where("enabled = ?", true).Order("id").Find(&snap.repos).Error; err != nil {
		return snap, err
	}
	if err = db.Select("id", "enabled").Find(&snap.chans).Error; err != nil {
		return snap, err
	}
	if err = db.Select("id", "enabled").Find(&snap.rules).Error; err != nil {
		return snap, err
	}
	return snap, nil
}

// handleFlow 给总览流向图与收件箱用：一次返回设备 → 来源 → 目的地、连线状态、待处理事项与全局计数。
func (s *Server) handleFlow(w http.ResponseWriter, r *http.Request) {
	out, err := s.flow(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) flow(ctx context.Context) (flowView, error) {
	snap, err := s.loadFlowSnapshot(ctx)
	if err != nil {
		return flowView{}, err
	}
	return s.buildFlowView(snap)
}

func (s *Server) buildFlowView(snap flowSnapshot) (flowView, error) {
	now := snap.now
	out := flowView{
		WindowDays:   int(overviewWindow / (24 * time.Hour)),
		Sources:      make([]overviewSource, 0, len(snap.sources)),
		Devices:      make([]flowDevice, 0, len(snap.subs)),
		Destinations: make([]flowDestination, 0, len(snap.dests)),
		Bindings:     make([]flowBinding, 0, len(snap.bindings)),
		Items:        []attentionItem{},
	}

	srcModelByID := make(map[uint]store.Source, len(snap.sources))
	fieldByID := map[uint]store.Field{}
	for _, x := range snap.sources {
		srcModelByID[x.ID] = x
		for _, f := range x.Fields {
			fieldByID[f.ID] = f
		}
		out.Sources = append(out.Sources, overviewSource{ID: x.ID, Key: x.Key, Name: x.Name, Enabled: x.Enabled})
		if x.Enabled {
			out.Counts.SourcesEnabled++
		}
	}
	out.Counts.Sources = len(snap.sources)
	srcByID := make(map[uint]*overviewSource, len(out.Sources))
	for i := range out.Sources {
		srcByID[out.Sources[i].ID] = &out.Sources[i]
	}

	identKey := make(map[uint]string, len(snap.idents))
	out.Counts.Identities = len(snap.idents)
	for _, a := range snap.idents {
		identKey[a.ID] = a.Key
		src := srcByID[a.SourceID]
		if src == nil {
			continue
		}
		src.Identities++
		if src.LastSeenAt == nil || a.LastSeenAt.After(*src.LastSeenAt) {
			t := a.LastSeenAt
			src.LastSeenAt = &t
		}
		if a.ProbeStatus == store.ProbeStatusInvalid {
			src.Invalid++
			if src.Enabled {
				identID := a.ID
				it := makeSourceAttentionItem(itemInvalid, srcModelByID[a.SourceID], &identID, identKey)
				it.Error = a.ProbeMessage
				if a.ProbeCheckedAt != nil {
					t := *a.ProbeCheckedAt
					it.At = &t
				} else {
					t := a.LastSeenAt
					it.At = &t
				}
				out.Items = append(out.Items, it)
			}
		}
	}

	for _, v := range snap.versions {
		src := srcByID[v.SourceID]
		if src == nil {
			continue
		}
		srcModel := srcModelByID[v.SourceID]
		f := fieldByID[v.FieldID]

		if v.Status == store.VersionPendingReview {
			src.PendingReview++
			if src.Enabled {
				it := makeSourceAttentionItem(itemPendingReview, srcModel, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID = f.Key, fieldLabel(f), v.ID
				at := v.CreatedAt
				it.At = &at
				vv, err := s.viewVersion(v, f)
				if err != nil {
					return out, err
				}
				it.Value, it.Masked = vv.Value, vv.Masked
				out.Items = append(out.Items, it)
			}
		}

		if v.Status == store.VersionRejected {
			src.Rejected++
			if src.Enabled {
				it := makeSourceAttentionItem(itemRejected, srcModel, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID = f.Key, fieldLabel(f), v.ID
				it.Error = v.Reason
				at := v.CreatedAt
				it.At = &at
				out.Items = append(out.Items, it)
			}
		}

		if v.Current && v.ExpiresAt != nil {
			if src.ExpiresAt == nil || v.ExpiresAt.Before(*src.ExpiresAt) {
				src.ExpiresAt = v.ExpiresAt
			}
			kind := classifyExpiry(v.ExpiresAt, now)
			switch kind {
			case itemExpired:
				src.Expired++
			case itemExpiring:
				src.Expiring++
			}
			if kind != "" && src.Enabled {
				it := makeSourceAttentionItem(kind, srcModel, v.IdentityID, identKey)
				it.Field, it.FieldName, it.VersionID, it.At = f.Key, fieldLabel(f), v.ID, v.ExpiresAt
				out.Items = append(out.Items, it)
			}
		}
	}

	for _, b := range snap.batches {
		if src := srcByID[b.SourceID]; src != nil && src.Enabled {
			out.Attention.Collecting++
		}
	}

	out.Counts.Subscriptions = len(snap.subs)
	for _, m := range snap.subs {
		d := flowDevice{ID: m.ID, Name: m.Name, Client: m.Client, TransportMode: m.TransportMode, SourceIDs: []uint{}}
		d.LastSeenAt = laterOf(m.LastFetchedAt, m.TransportLastAt)
		switch {
		case d.LastSeenAt != nil:
			d.Status = subConnected
			out.Counts.SubscriptionsConnected++
		case m.FileFetchedAt != nil:
			d.Status = subInstalled
		default:
			d.Status = subNotInstalled
		}
		covered := subscriptionSources(snap.sources, m)
		for _, x := range covered {
			d.SourceIDs = append(d.SourceIDs, x.ID)
		}
		d.Outdated = m.FileMitmHash != "" && m.FileMitmHash != mitmHash(subscriptionDocsFrom(snap.sources, m))
		out.Devices = append(out.Devices, d)

		subItem := func(kind string, at *time.Time) attentionItem {
			return attentionItem{
				Kind:             kind,
				Severity:         attentionSeverity(kind),
				SubscriptionID:   m.ID,
				SubscriptionName: m.Name,
				Client:           m.Client,
				At:               at,
			}
		}
		if d.Outdated {
			out.Attention.Outdated++
			out.Items = append(out.Items, subItem(itemOutdated, m.FileFetchedAt))
		}
		if d.LastSeenAt == nil {
			if isSubscriptionAwaitingKey(m) {
				out.Attention.AwaitingKey++
				out.Items = append(out.Items, subItem(itemAwaitingKey, m.FileFetchedAt))
			} else {
				out.Attention.NeverConnected++
				created := m.CreatedAt
				out.Items = append(out.Items, subItem(itemNeverConnected, &created))
			}
		}
	}

	destByID := make(map[uint]store.Destination, len(snap.dests))
	for _, d := range snap.dests {
		destByID[d.ID] = d
		if d.Enabled {
			out.Counts.DestinationsEnabled++
		}
	}
	out.Counts.Destinations = len(snap.dests)
	out.Counts.Bindings = len(snap.bindings)

	byBinding := map[uint][]store.PushJob{}
	for _, j := range snap.latest {
		byBinding[j.BindingID] = append(byBinding[j.BindingID], j)
	}

	worstOf := map[uint]flowBinding{}
	destBindCount := map[uint]int{}
	destLastAt := map[uint]*time.Time{}
	activeBindings := map[uint]store.Binding{}
	for _, b := range snap.bindings {
		if src := srcByID[b.SourceID]; src != nil {
			src.Bindings++
		}
		d := destByID[b.DestinationID]
		fb := flowBinding{
			ID:            b.ID,
			SourceID:      b.SourceID,
			DestinationID: b.DestinationID,
			Mode:          b.Mode,
			Enabled:       b.Enabled && d.Enabled,
		}
		destBindCount[b.DestinationID]++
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
			if w, ok := worstOf[b.DestinationID]; !ok || pushRank[fb.State] > pushRank[w.State] {
				worstOf[b.DestinationID] = fb
			}
			if fb.LastAt != nil && (destLastAt[b.DestinationID] == nil || fb.LastAt.After(*destLastAt[b.DestinationID])) {
				destLastAt[b.DestinationID] = fb.LastAt
			}
		}
		out.Bindings = append(out.Bindings, fb)
	}

	for _, d := range snap.dests {
		fd := flowDestination{
			ID:       d.ID,
			Name:     d.Name,
			Kind:     d.Kind,
			Enabled:  d.Enabled,
			Bindings: destBindCount[d.ID],
			LastAt:   destLastAt[d.ID],
		}
		if w, ok := worstOf[d.ID]; ok {
			fd.State, fd.LastError = w.State, w.LastError
		}
		out.Destinations = append(out.Destinations, fd)
	}

	for _, j := range snap.latest {
		b, ok := activeBindings[j.BindingID]
		if !ok {
			continue
		}
		src := srcByID[b.SourceID]
		if src == nil {
			continue
		}
		st := pushState(j)
		kind := ""
		switch st {
		case store.PushFailed:
			src.PushFailed++
			kind = itemPushFailed
		case pushRetrying:
			src.PushRetrying++
			kind = itemPushRetrying
		}
		if kind != "" && src.Enabled {
			it := makeSourceAttentionItem(kind, srcModelByID[b.SourceID], j.IdentityID, identKey)
			d := destByID[b.DestinationID]
			it.PushID, it.BindingID, it.DestinationID, it.DestinationName = j.ID, b.ID, d.ID, d.Name
			it.Error, it.Attempts = j.LastError, j.Attempts
			at := jobTime(j)
			it.At = &at
			out.Items = append(out.Items, it)
		}
	}

	// 检查仓库缓存索引中是否有针对已导入来源的新版本。
	repoByID := make(map[uint]store.Repo, len(snap.repos))
	repoVersions := make(map[uint]map[string]int, len(snap.repos))
	for _, repo := range snap.repos {
		repoByID[repo.ID] = repo
		repoVersions[repo.ID] = parseRepoLatestVersions(repo)
	}
	for _, x := range snap.sources {
		if !x.Enabled || x.OriginRepoID == nil {
			continue
		}
		repo, ok := repoByID[*x.OriginRepoID]
		if !ok {
			continue
		}
		latestVer := repoVersions[repo.ID][x.Key]
		if latestVer > x.OriginVersion {
			out.Attention.RepoUpdate++
			it := makeSourceAttentionItem(itemRepoUpdate, x, nil, identKey)
			it.RepoID, it.RepoName = repo.ID, repo.Name
			it.CurrentVersion, it.LatestVersion = x.OriginVersion, latestVer
			it.At = repo.LastFetchedAt
			out.Items = append(out.Items, it)
		}
	}

	for _, src := range out.Sources {
		if !src.Enabled {
			continue
		}
		out.Attention.PendingReview += src.PendingReview
		out.Attention.PushFailed += src.PushFailed
		out.Attention.PushRetrying += src.PushRetrying
		out.Attention.Expiring += src.Expiring
		out.Attention.Expired += src.Expired
		out.Attention.Invalid += src.Invalid
		out.Attention.Rejected += src.Rejected
	}

	for _, c := range snap.chans {
		if c.Enabled {
			out.Counts.ChannelsEnabled++
		}
	}
	out.Counts.Channels = len(snap.chans)
	for _, x := range snap.rules {
		if x.Enabled {
			out.Counts.RulesEnabled++
		}
	}
	out.Counts.Rules = len(snap.rules)

	sortAttentionItems(out.Items)
	return out, nil
}

// subscriptionSources 是订阅覆盖的来源（不管启用没有），顺序同 srcs。
func subscriptionSources(srcs []store.Source, m store.Subscription) []store.Source {
	if m.AllSources {
		return srcs
	}
	var list []string
	_ = json.Unmarshal([]byte(m.SourceKeys), &list)
	keys := map[string]bool{}
	for _, k := range list {
		keys[k] = true
	}
	var out []store.Source
	for _, x := range srcs {
		if keys[x.Key] {
			out = append(out, x)
		}
	}
	return out
}

// jobTime 是任务最近一次有动静的时间：结束了取结束时间，否则取创建时间。
func jobTime(j store.PushJob) time.Time {
	if j.FinishedAt != nil {
		return *j.FinishedAt
	}
	return j.CreatedAt
}
