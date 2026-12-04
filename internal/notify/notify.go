package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/store"
)

// SettingAdminURL 是 settings 表中管理界面访问地址的键名，用于为外部通知生成直达链接。
const SettingAdminURL = "network.admin_url"

// NormalizeAdminURL 去除首尾空白和末尾斜杠；地址不合法时返回空串。
func NormalizeAdminURL(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return raw
}

// ValidateAdminURL 校验可选的管理界面访问地址；允许留空。
func ValidateAdminURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if NormalizeAdminURL(trimmed) == "" {
		return errors.New("管理界面地址须以 http:// 或 https:// 开头，且不含查询参数或片段")
	}
	return nil
}

// Format 把事件写成通知文案，只用事件里的名字和字段名。
func Format(e events.Event) Message {
	src := e.SourceName
	if src == "" {
		src = e.SourceKey
	}
	who := src
	if e.IdentityKey != "" {
		who += " · " + e.IdentityKey
	}
	fields := strings.Join(e.Fields, "、")
	m := Message{Event: e.Type, At: e.At, Link: e.Link}
	switch e.Type {
	case events.IdentityNew:
		m.Title, m.Body = "Ferry：发现新身份", who
	case events.ValueUpdated:
		m.Title, m.Body = "Ferry：登录态已更新", who+"："+fields
		if e.Detail != "" {
			m.Body += "（" + e.Detail + "）"
		}
	case events.ValueRejected:
		m.Title, m.Body = "Ferry：新值被驳回", who+"："+fields
		if e.Detail != "" {
			m.Body += "\n原因：" + e.Detail
		}
	case events.ValuePendingReview:
		m.Title, m.Body = "Ferry：新值待审核", who+"："+fields
		if e.Detail != "" {
			m.Body += "\n" + e.Detail
		}
	case events.PushFailed:
		m.Title, m.Body = "Ferry：推送失败", who+"："+fields+"\n"+e.Detail
	case events.ValueExpiring:
		m.Title, m.Body = "Ferry：登录态即将过期", who+"："+fields
		if e.ExpiresAt != nil {
			m.Body += "\n将于 " + e.ExpiresAt.Local().Format("01-02 15:04") + " 过期，请在 App 中刷新登录态"
		}
	case events.ValueInvalid:
		m.Title, m.Body = "Ferry：登录态已失效", who
		if fields != "" {
			m.Body += "：" + fields
		}
		if e.Detail != "" {
			m.Body += "\n" + e.Detail
		}
	case events.MitmChanged:
		m.Title = "Ferry：订阅待更新"
		m.Body = "订阅「" + e.Subject + "」的 MITM 域名已变更，点击此通知可在客户端中更新订阅"
	case events.RepoUpdateAvailable:
		m.Title = "Ferry：来源仓库有可用更新"
		m.Body = e.Detail
		if m.Body == "" {
			m.Body = e.Subject
		}
	default:
		m.Title, m.Body = "Ferry："+e.Type, who
	}
	return m
}

// FormatWithAdminURL 生成通知文案，并在事件本身未带 Link 且配置了管理界面地址时补齐直达管理界面的链接。
func FormatWithAdminURL(e events.Event, adminURL string) Message {
	m := Format(e)
	if m.Link != "" {
		return m
	}
	base := NormalizeAdminURL(adminURL)
	if base == "" {
		return m
	}
	switch e.Type {
	case events.ValuePendingReview, events.ValueExpiring, events.ValueInvalid:
		if e.SourceID > 0 {
			m.Link = base + "/sources/" + strconv.FormatUint(uint64(e.SourceID), 10)
			if e.IdentityID > 0 {
				m.Link += "?identity=" + strconv.FormatUint(uint64(e.IdentityID), 10)
			}
		} else {
			m.Link = base + "/"
		}
	case events.PushFailed:
		switch {
		case e.DestinationID > 0:
			m.Link = base + "/destinations/" + strconv.FormatUint(uint64(e.DestinationID), 10)
		case e.SourceID > 0:
			m.Link = base + "/sources/" + strconv.FormatUint(uint64(e.SourceID), 10)
		default:
			m.Link = base + "/activity"
		}
	case events.MitmChanged:
		if e.SubscriptionID > 0 {
			m.Link = base + "/subscriptions/" + strconv.FormatUint(uint64(e.SubscriptionID), 10)
		} else {
			m.Link = base + "/subscriptions"
		}
	case events.RepoUpdateAvailable:
		m.Link = base + "/sources/hub"
	}
	return m
}

// Service 按规则分发通知。Decrypt 解密渠道配置，由调用方注入。
type Service struct {
	DB      *gorm.DB
	HTTP    *http.Client
	Decrypt func(store.Channel) (Config, error)
	// Audit 记录每次发送的结果（只有渠道名和成败，不含内容里的敏感信息）。
	Audit func(action, target, detail string)
	// BaseContext 是后台发送通知时继承的根上下文，用于优雅停机取消；为空时回退到 context.Background()。
	BaseContext context.Context

	wg sync.WaitGroup
}

func decodeList[T any](raw string) []T {
	var out []T
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func (s *Service) adminURL(ctx context.Context) string {
	if s.DB == nil {
		return ""
	}
	var row store.Setting
	if err := s.DB.WithContext(ctx).Where(map[string]any{"key": SettingAdminURL}).First(&row).Error; err != nil {
		return ""
	}
	return NormalizeAdminURL(row.Value)
}

// channelsFor 返回事件要发往的渠道（去重）。
func (s *Service) channelsFor(ctx context.Context, e events.Event) ([]store.Channel, error) {
	var rules []store.NotifyRule
	if err := s.DB.WithContext(ctx).Where("enabled = ?", true).Find(&rules).Error; err != nil {
		return nil, err
	}
	want := map[uint]bool{}
	for _, r := range rules {
		match := false
		for _, t := range decodeList[string](r.Events) {
			match = match || t == e.Type
		}
		if !match {
			continue
		}
		if keys := decodeList[string](r.SourceKeys); len(keys) > 0 && e.SourceKey != "" {
			hit := false
			for _, k := range keys {
				hit = hit || k == e.SourceKey
			}
			if !hit {
				continue
			}
		}
		for _, id := range decodeList[uint](r.ChannelIDs) {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	var chans []store.Channel
	err := s.DB.WithContext(ctx).Where("id IN ? AND enabled = ?", ids, true).Order("id").Find(&chans).Error
	return chans, err
}

// Dispatch 同步地把事件发到所有匹配的渠道，返回失败的个数。
func (s *Service) Dispatch(ctx context.Context, e events.Event) int {
	chans, err := s.channelsFor(ctx, e)
	if err != nil {
		slog.Error("查询通知规则失败", "err", err)
		return 0
	}
	m := FormatWithAdminURL(e, s.adminURL(ctx))
	failed := 0
	for _, ch := range chans {
		err := s.SendTo(ctx, ch, m)
		if err != nil {
			failed++
			slog.Warn("发送通知失败", "channel", ch.Name, "event", e.Type, "err", err)
		}
		if s.Audit != nil {
			result := "ok"
			if err != nil {
				result = err.Error()
			}
			s.Audit("notify."+e.Type, "channel:"+ch.Name, result)
		}
	}
	return failed
}

// SendTo 用一个渠道发一条通知。
func (s *Service) SendTo(ctx context.Context, ch store.Channel, m Message) error {
	c, err := s.Decrypt(ch)
	if err != nil {
		return fmt.Errorf("解密通知渠道配置失败：%w", err)
	}
	return Send(ctx, s.HTTP, ch.Kind, c, m)
}

// OnEvent 订阅事件总线。通知在后台发送，不拖慢回传和推送，并由 WaitGroup 追踪以便优雅停机等待。
func (s *Service) OnEvent(e events.Event) {
	base := s.BaseContext
	if base == nil {
		base = context.Background()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(base, time.Minute)
		defer cancel()
		s.Dispatch(ctx, e)
	}()
}

// Wait 等待所有在途的 OnEvent 后台发送协程退出，或直到 ctx 超时/取消。
func (s *Service) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
