package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/push"
	"github.com/lonelyman0108/ferry/internal/store"
)

// ingest 返回缓存的回传处理服务，共用即时唤醒通道。
func (s *Server) ingest() (*ingest.Service, error) {
	s.mu.RLock()
	if s.ingestSvc != nil {
		svc := s.ingestSvc
		s.mu.RUnlock()
		return svc, nil
	}
	s.mu.RUnlock()

	b, err := s.box()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ingestSvc != nil {
		return s.ingestSvc, nil
	}
	if s.st == nil {
		return nil, errors.New("尚未初始化")
	}
	svc := &ingest.Service{
		DB:   s.st.DB,
		Box:  b,
		Bus:  s.Bus,
		Now:  func() time.Time { return s.now() },
		HTTP: s.HTTP,
	}
	svc.SetWake(s.batchWakeCh)
	s.ingestSvc = svc
	return svc, nil
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	var in ingest.SyncInput
	if !decodeJSON(w, r, &in) {
		return
	}
	m := r.Context().Value(subscriptionKey{}).(store.Subscription)
	status, body, err := s.syncReply(r, m, in)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, status, body)
}

// syncReply 处理一次回传，返回状态码和正文；明文和加密两个入口共用。返回 err 时调用方按内部错误处理。
func (s *Server) syncReply(r *http.Request, m store.Subscription, in ingest.SyncInput) (int, any, error) {
	svc, err := s.ingest()
	if err != nil {
		return 0, nil, err
	}
	res, err := svc.Sync(r.Context(), m, in)
	var bad *ingest.BadInputError
	switch {
	case errors.Is(err, ingest.ErrUnknownSource):
		return http.StatusNotFound, errorBody{Error: err.Error()}, nil
	case errors.As(err, &bad):
		return http.StatusBadRequest, errorBody{Error: bad.Error()}, nil
	case err != nil:
		return 0, nil, err
	}
	if res.Result != ingest.ResultUnchanged {
		// 审计只记字段名和结果，不记值。
		keys := make([]string, 0, len(in.Fields))
		for k := range in.Fields {
			keys = append(keys, k)
		}
		detail := joinSorted(keys)
		// 收下了新值、但有字段没通过时，结果记为 accepted，没通过的字段单独写出来。
		if res.Result == ingest.ResultAccepted && len(res.Rejected) > 0 {
			bad := make([]string, 0, len(res.Rejected))
			for k := range res.Rejected {
				bad = append(bad, k)
			}
			detail += "；未通过校验：" + joinSorted(bad)
		}
		s.audit(r, "subscription:"+strconv.FormatUint(uint64(m.ID), 10), "sync."+res.Result, "source:"+in.Source, detail)
	}
	return http.StatusOK, res, nil
}

// RunWorkers 在后台即时响应批次与推送唤醒并定时兜底处理，同时执行定期清理、过期检测、定期有效性检测与仓库更新检查。
func (s *Server) RunWorkers(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	var lastCleanup, lastHourly, lastNonceCleanup, lastRepoCheck time.Time

	runDueBatches := func() {
		if s.store() == nil {
			return
		}
		svc, err := s.ingest()
		if err != nil {
			return
		}
		if _, err := svc.ProcessDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("处理回传批次失败", "err", err)
		}
	}
	runDuePushes := func() {
		if s.store() == nil {
			return
		}
		p, err := s.pusher()
		if err != nil {
			return
		}
		if _, err := p.ProcessDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("执行推送任务失败", "err", err)
		}
	}
	runPeriodic := func() {
		if s.store() == nil {
			return
		}
		now := s.now()
		if now.Sub(lastNonceCleanup) >= 10*time.Minute {
			if _, err := s.cleanupNonces(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("清理过期的 nonce 记录失败", "err", err)
			}
			lastNonceCleanup = now
		}
		if now.Sub(lastHourly) >= time.Hour {
			if _, err := s.cleanupSessions(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("清理过期会话失败", "err", err)
			}
			if svc, err := s.ingest(); err == nil {
				if _, err := svc.CheckExpiring(ctx); err != nil && !errors.Is(err, context.Canceled) {
					slog.Error("检查即将过期的值失败", "err", err)
				}
				if _, err := svc.CheckPeriodicProbes(ctx); err != nil && !errors.Is(err, context.Canceled) {
					slog.Error("执行定期有效性检测失败", "err", err)
				}
				lastHourly = now
			}
		}
		if now.Sub(lastCleanup) >= 24*time.Hour {
			if svc, err := s.ingest(); err == nil {
				if n, err := svc.Cleanup(ctx); err != nil && !errors.Is(err, context.Canceled) {
					slog.Error("清理旧版本失败", "err", err)
				} else if n > 0 {
					slog.Info("按保留策略清理了旧版本", "count", n)
				}
			}
			if p, err := s.pusher(); err == nil {
				if err := p.Cleanup(ctx, push.DefaultKeepDays, push.DefaultKeepPerBinding); err != nil && !errors.Is(err, context.Canceled) {
					slog.Error("清理历史推送记录失败", "err", err)
				}
			}
			lastCleanup = now
		}
		if now.Sub(lastRepoCheck) >= 24*time.Hour {
			if err := s.checkRepoUpdates(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("检查来源仓库更新失败", "err", err)
			}
			lastRepoCheck = now
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.batchWakeCh:
			runDueBatches()
		case <-s.pushWakeCh:
			runDuePushes()
		case <-t.C:
			runPeriodic()
			runDueBatches()
			runDuePushes()
		}
	}
}

// rateLimiter 是按键计数的固定窗口限流，只在内存里。
type rateLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	counts map[string]windowCount
}

type windowCount struct {
	start time.Time
	n     int
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, counts: map[string]windowCount{}}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.counts[key]
	if now.Sub(c.start) >= l.window {
		c = windowCount{start: now}
		if len(l.counts) > 10000 {
			for k, v := range l.counts {
				if now.Sub(v.start) >= l.window {
					delete(l.counts, k)
				}
			}
		}
	}
	c.n++
	l.counts[key] = c
	return c.n <= l.max
}

// limitByIP 按来源 IP 限流手机端接口。
func (s *Server) limitByIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.phoneLimiter.allow(s.clientIP(r), s.now()) {
			writeError(w, http.StatusTooManyRequests, "请求过于频繁")
			return
		}
		next.ServeHTTP(w, r)
	})
}
