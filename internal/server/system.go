package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/lonelyman0108/ferry/internal/buildinfo"
	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/ghnet"
	"github.com/lonelyman0108/ferry/internal/store"
)

// systemView 是系统信息页的内容。不含任何密钥和原值：连接串里的密码打码，主密钥只说从哪里来。
type systemView struct {
	Build struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Date    string `json:"date"`
		Go      string `json:"go"`
		OS      string `json:"os"`
		Arch    string `json:"arch"`
	} `json:"build"`
	Runtime struct {
		Container bool      `json:"container"`
		StartedAt time.Time `json:"started_at"`
		Timezone  string    `json:"timezone"`
		Listen    string    `json:"listen"`
	} `json:"runtime"`
	Database struct {
		Driver  string `json:"driver"`
		Version string `json:"version"`
		Target  string `json:"target"`
		// Size 是 SQLite 数据库文件（含 WAL）的字节数，其他数据库为 0。
		Size int64 `json:"size"`
	} `json:"database"`
	Config struct {
		Path    string         `json:"path"`
		Exists  bool           `json:"exists"`
		Sources config.Sources `json:"sources"`
	} `json:"config"`
	Counts struct {
		Sources       int64 `json:"sources"`
		Identities    int64 `json:"identities"`
		Versions      int64 `json:"versions"`
		Subscriptions int64 `json:"subscriptions"`
		Destinations  int64 `json:"destinations"`
		Pushes        int64 `json:"pushes"`
	} `json:"counts"`
}

// handleSystem 返回系统信息，只给登录的管理员。
func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	out, err := s.system(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) system(ctx context.Context) (systemView, error) {
	var v systemView
	v.Build.Version, v.Build.Commit, v.Build.Date = buildinfo.Version, buildinfo.Commit, buildinfo.Date
	v.Build.Go, v.Build.OS, v.Build.Arch = runtime.Version(), runtime.GOOS, runtime.GOARCH

	v.Runtime.Container = inContainer()
	v.Runtime.StartedAt = s.startedAt
	name, offset := time.Now().Zone()
	v.Runtime.Timezone = time.Local.String() + "（" + name + " " + utcOffset(offset) + "）"
	v.Runtime.Listen = s.listen

	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	v.Config.Path = s.configPath
	_, err := os.Stat(s.configPath)
	v.Config.Exists = err == nil
	v.Config.Sources = cfg.Sources

	db := s.store().DB.WithContext(ctx)
	v.Database.Driver = cfg.Database.Driver
	v.Database.Target = maskDSN(cfg.Database.DSN)
	query := map[string]string{
		config.DriverSQLite:   "SELECT sqlite_version()",
		config.DriverPostgres: "SHOW server_version",
		config.DriverMySQL:    "SELECT VERSION()",
	}[cfg.Database.Driver]
	if query != "" {
		_ = db.Raw(query).Scan(&v.Database.Version).Error
	}
	if cfg.Database.Driver == config.DriverSQLite {
		path, _, _ := strings.Cut(cfg.Database.DSN, "?")
		for _, p := range []string{path, path + "-wal"} {
			if fi, err := os.Stat(p); err == nil {
				v.Database.Size += fi.Size()
			}
		}
	}

	for _, c := range []struct {
		model any
		n     *int64
	}{
		{&store.Source{}, &v.Counts.Sources},
		{&store.Identity{}, &v.Counts.Identities},
		{&store.Version{}, &v.Counts.Versions},
		{&store.Subscription{}, &v.Counts.Subscriptions},
		{&store.Destination{}, &v.Counts.Destinations},
		{&store.PushJob{}, &v.Counts.Pushes},
	} {
		if err := db.Model(c.model).Count(c.n).Error; err != nil {
			return v, err
		}
	}
	return v, nil
}

// inContainer 判断是否跑在容器里：官方镜像设了 FERRY_CONTAINER，Docker 还会在根目录放 /.dockerenv。
func inContainer() bool {
	if os.Getenv("FERRY_CONTAINER") != "" {
		return true
	}
	_, err := os.Stat("/.dockerenv")
	return err == nil
}

func utcOffset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	return fmt.Sprintf("UTC%s%02d:%02d", sign, sec/3600, sec%3600/60)
}

// updateView 是检查更新的结果。Newer 只在当前是正式版本号、且最新版本更高时为 true。
type updateView struct {
	Current   string    `json:"current"`
	Channel   string    `json:"channel"`
	Latest    string    `json:"latest"`
	URL       string    `json:"url"`
	Newer     bool      `json:"newer"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

// updateTTL 内重复检查直接用上次的结果，免得每次打开页面都请求 GitHub。
const updateTTL = time.Hour

// handleSystemUpdate 查 GitHub 上的最新版本。失败时把原因放在 error 里返回 200，页面照常显示；
// 请求外部网络前释放锁，且不缓存临时网络错误。
func (s *Server) handleSystemUpdate(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("force") == "" {
		s.updateMu.Lock()
		cached := s.update
		s.updateMu.Unlock()
		if cached != nil && s.now().Sub(cached.CheckedAt) < updateTTL {
			writeJSON(w, http.StatusOK, cached)
			return
		}
	}
	v := &updateView{
		Current:   buildinfo.Version,
		Channel:   buildChannel(buildinfo.Version),
		CheckedAt: s.now(),
	}
	latest, url, err := s.latestRelease(r.Context())
	if err != nil {
		v.Error = err.Error()
	} else {
		v.Latest, v.URL = latest, url
		v.Newer = newerVersion(latest, buildinfo.Version)
		s.updateMu.Lock()
		s.update = v
		s.updateMu.Unlock()
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) latestRelease(ctx context.Context) (tag, url string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.releaseURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "ferry/"+buildinfo.Version)

	client, err := s.githubClient(ctx, 5*time.Second)
	if err != nil {
		return "", "", errors.New("初始化网络客户端失败")
	}
	// 收到第一个跳转响应即停下，从 Location 头提取版本号，避免继续下载整个 Release 页面。
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", "", errors.New("连接 GitHub 失败")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		loc := resp.Header.Get("Location")
		t, u, ok := ghnet.ExtractReleaseTag(loc, buildinfo.Repo)
		if !ok {
			return "", "", errors.New("暂无已发布版本")
		}
		return t, u, nil
	case http.StatusNotFound:
		return "", "", errors.New("暂无已发布版本")
	case http.StatusOK:
		// 部分镜像不支持 releases/latest 跳转，直接返回 200 落地页。
		return "", "", errors.New("未获取到版本跳转地址（当前镜像不支持 releases/latest 跳转）")
	default:
		return "", "", errors.New("GitHub 返回 " + resp.Status)
	}
}

// buildChannel 按构建版本号区分发布渠道：正式版（vX.Y.Z / X.Y.Z）、预览版（edge）与其他开发构建。
func buildChannel(version string) string {
	if version == "edge" {
		return "edge"
	}
	if sv, ok := parseSemver(version); ok && sv.pre == "" {
		return "release"
	}
	return "dev"
}

// newerVersion 比较语义化版本号：latest 比 current 高时为 true，正式版高于同号预发布版。
// current 不是合法语义化版本号（如 dev、edge）时不比较。
func newerVersion(latest, current string) bool {
	l, ok1 := parseSemver(latest)
	c, ok2 := parseSemver(current)
	if !ok1 || !ok2 {
		return false
	}
	return compareSemver(l, c) > 0
}

type semver struct {
	core [3]int
	pre  string
}

func parseSemver(v string) (semver, bool) {
	var out semver
	v = strings.TrimPrefix(v, "v")
	v, _, _ = strings.Cut(v, "+")
	core, pre, hasPre := strings.Cut(v, "-")
	if hasPre && pre == "" {
		return out, false
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" {
			return out, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out.core[i] = n
	}
	out.pre = pre
	return out, true
}

func compareSemver(a, b semver) int {
	for i := range a.core {
		if a.core[i] != b.core[i] {
			if a.core[i] > b.core[i] {
				return 1
			}
			return -1
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	}
	pa := strings.Split(a.pre, ".")
	pb := strings.Split(b.pre, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] == pb[i] {
			continue
		}
		na, erra := strconv.Atoi(pa[i])
		nb, errb := strconv.Atoi(pb[i])
		switch {
		case erra == nil && errb == nil:
			if na > nb {
				return 1
			}
			return -1
		case erra == nil:
			return -1
		case errb == nil:
			return 1
		case pa[i] > pb[i]:
			return 1
		default:
			return -1
		}
	}
	if len(pa) > len(pb) {
		return 1
	}
	if len(pa) < len(pb) {
		return -1
	}
	return 0
}
