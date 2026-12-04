package server

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/store"
)

// 待处理条目的类型。action 是需要立即动手处理的事项，其余为提醒。
const (
	itemPendingReview  = "pending_review"
	itemPushFailed     = "push_failed"
	itemPushRetrying   = "push_retrying"
	itemInvalid        = "invalid"
	itemExpired        = "expired"
	itemExpiring       = "expiring"
	itemRejected       = "rejected"
	itemAwaitingKey    = "awaiting_key"
	itemOutdated       = "outdated"
	itemNeverConnected = "never_connected"
	itemRepoUpdate     = "repo_update"

	severityAction = "action"
	severityNotice = "notice"
)

// itemOrder 是条目的排列顺序：需要立即处理的在前，同类按时间排序。
var itemOrder = map[string]int{
	itemPushFailed:     0,
	itemPendingReview:  1,
	itemInvalid:        2,
	itemPushRetrying:   3,
	itemExpired:        4,
	itemExpiring:       5,
	itemRejected:       6,
	itemAwaitingKey:    7,
	itemOutdated:       8,
	itemNeverConnected: 9,
	itemRepoUpdate:     10,
}

// attentionItem 是总览与来源链路里的一条待处理事项，携带就地处理所需的关联 ID。
type attentionItem struct {
	Kind              string     `json:"kind"`
	Severity          string     `json:"severity"`
	SourceID          uint       `json:"source_id,omitempty"`
	SourceName        string     `json:"source_name,omitempty"`
	SourceDescription string     `json:"source_description,omitempty"`
	IdentityID        uint       `json:"identity_id,omitempty"`
	IdentityKey       string     `json:"identity_key,omitempty"`
	Field             string     `json:"field,omitempty"`
	FieldName         string     `json:"field_name,omitempty"`
	VersionID         uint       `json:"version_id,omitempty"`
	Value             string     `json:"value,omitempty"`
	Masked            bool       `json:"masked,omitempty"`
	PushID            uint       `json:"push_id,omitempty"`
	BindingID         uint       `json:"binding_id,omitempty"`
	DestinationID     uint       `json:"destination_id,omitempty"`
	DestinationName   string     `json:"destination_name,omitempty"`
	SubscriptionID    uint       `json:"subscription_id,omitempty"`
	SubscriptionName  string     `json:"subscription_name,omitempty"`
	Client            string     `json:"client,omitempty"`
	RepoID            uint       `json:"repo_id,omitempty"`
	RepoName          string     `json:"repo_name,omitempty"`
	CurrentVersion    int        `json:"current_version,omitempty"`
	LatestVersion     int        `json:"latest_version,omitempty"`
	Error             string     `json:"error,omitempty"`
	Attempts          int        `json:"attempts,omitempty"`
	At                *time.Time `json:"at"`
}

func attentionSeverity(kind string) string {
	switch kind {
	case itemPushFailed, itemPendingReview, itemInvalid:
		return severityAction
	default:
		return severityNotice
	}
}

func sortAttentionItems(items []attentionItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if itemOrder[a.Kind] != itemOrder[b.Kind] {
			return itemOrder[a.Kind] < itemOrder[b.Kind]
		}
		if a.At == nil || b.At == nil {
			return b.At == nil && a.At != nil
		}
		// 即将过期与已过期的按到期先后排列，其余按时间倒序。
		if a.Kind == itemExpiring || a.Kind == itemExpired {
			return a.At.Before(*b.At)
		}
		return a.At.After(*b.At)
	})
}

// isSubscriptionAwaitingKey 判断订阅是否处于“已下载加密订阅文件、等待在客户端填入传输密钥”的状态。
func isSubscriptionAwaitingKey(m store.Subscription) bool {
	return m.TransportMode == store.TransportSealed && m.FileFetchedAt != nil && m.TransportLastAt == nil && m.LastFetchedAt == nil
}

// parseRepoLatestVersions 解析单个仓库缓存的 index.json，返回 key → 最新版本号映射。
func parseRepoLatestVersions(repo store.Repo) map[string]int {
	if repo.CachedIndex == "" {
		return nil
	}
	var cached repoCachedData
	if json.Unmarshal([]byte(repo.CachedIndex), &cached) != nil {
		return nil
	}
	out := make(map[string]int, len(cached.Items))
	for _, ci := range cached.Items {
		if ci.Key != "" && ci.Version > out[ci.Key] {
			out[ci.Key] = ci.Version
		}
	}
	return out
}

// makeSourceAttentionItem 为来源关联的待处理项填充通用字段；对过期、即将过期与检测失效条目附带来源操作说明。
func makeSourceAttentionItem(kind string, src store.Source, identityID *uint, identKey map[uint]string) attentionItem {
	it := attentionItem{
		Kind:       kind,
		Severity:   attentionSeverity(kind),
		SourceID:   src.ID,
		SourceName: src.Name,
	}
	if kind == itemExpiring || kind == itemExpired || kind == itemInvalid {
		it.SourceDescription = src.Description
	}
	if identityID != nil {
		it.IdentityID = *identityID
		it.IdentityKey = identKey[*identityID]
	}
	return it
}

// classifyExpiry 判断当前值是否已过期或处于即将过期窗口内，返回对应待处理类型或空串。
func classifyExpiry(expiresAt *time.Time, now time.Time) string {
	if expiresAt == nil {
		return ""
	}
	switch {
	case !expiresAt.After(now):
		return itemExpired
	case expiresAt.Before(now.Add(ingest.ExpiringHorizon)):
		return itemExpiring
	default:
		return ""
	}
}
