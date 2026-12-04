package server

import (
	"context"
	"net/http"
	"time"

	"github.com/lonelyman0108/ferry/internal/ingest"
)

// overviewWindow 是总览里“最近”的统计范围；expiringWithin 与主动过期提醒共用同一窗口。
const (
	overviewWindow = 7 * 24 * time.Hour
	expiringWithin = ingest.ExpiringHorizon
)

// overviewAttention 是需要处理的事。停用的来源不算；推送只看启用的推送规则和目的地，
// 且每个“推送规则 + 身份”只看最近一次任务：失败了算失败，排队中带着错误算等待重试。
type overviewAttention struct {
	PendingReview  int `json:"pending_review"`
	PushFailed     int `json:"push_failed"`
	PushRetrying   int `json:"push_retrying"`
	Expiring       int `json:"expiring"`
	Expired        int `json:"expired"`
	Invalid        int `json:"invalid"`
	Rejected       int `json:"rejected"`
	Collecting     int `json:"collecting"`
	AwaitingKey    int `json:"awaiting_key"`
	NeverConnected int `json:"never_connected"`
	// Outdated 是手机上那份订阅的 MITM 域名已经过时、需要在客户端里更新的订阅数。
	Outdated   int `json:"outdated"`
	RepoUpdate int `json:"repo_update"`
}

type overviewCounts struct {
	Sources                int `json:"sources"`
	SourcesEnabled         int `json:"sources_enabled"`
	Subscriptions          int `json:"subscriptions"`
	SubscriptionsConnected int `json:"subscriptions_connected"`
	Identities             int `json:"identities"`
	Destinations           int `json:"destinations"`
	DestinationsEnabled    int `json:"destinations_enabled"`
	Bindings               int `json:"bindings"`
	Channels               int `json:"channels"`
	ChannelsEnabled        int `json:"channels_enabled"`
	Rules                  int `json:"rules"`
	RulesEnabled           int `json:"rules_enabled"`
}

// overviewSource 是一个来源的状态，口径同 overviewAttention；Rejected 只算 overviewWindow 内的。
type overviewSource struct {
	ID            uint       `json:"id"`
	Key           string     `json:"key"`
	Name          string     `json:"name"`
	Enabled       bool       `json:"enabled"`
	Identities    int        `json:"identities"`
	LastSeenAt    *time.Time `json:"last_seen_at"`
	PendingReview int        `json:"pending_review"`
	Rejected      int        `json:"rejected"`
	PushFailed    int        `json:"push_failed"`
	PushRetrying  int        `json:"push_retrying"`
	Expiring      int        `json:"expiring"`
	Expired       int        `json:"expired"`
	Invalid       int        `json:"invalid"`
	Bindings      int        `json:"bindings"`
	// ExpiresAt 是各身份当前值里最早的过期时间。
	ExpiresAt *time.Time `json:"expires_at"`
}

type overviewView struct {
	WindowDays int               `json:"window_days"`
	Attention  overviewAttention `json:"attention"`
	Counts     overviewCounts    `json:"counts"`
	Sources    []overviewSource  `json:"sources"`
	// Items 是 Attention 里各项计数对应的条目（收集中除外），带着就地处理需要的 id。
	Items []attentionItem `json:"items"`
}

// handleOverview 给总览和侧栏角标用：复用统一流向快照，避免重复查库与口径漂移。
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	out, err := s.overview(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) overview(ctx context.Context) (overviewView, error) {
	fv, err := s.flow(ctx)
	if err != nil {
		return overviewView{}, err
	}
	return overviewView{
		WindowDays: fv.WindowDays,
		Attention:  fv.Attention,
		Counts:     fv.Counts,
		Sources:    fv.Sources,
		Items:      fv.Items,
	}, nil
}
