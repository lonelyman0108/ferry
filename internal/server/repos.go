package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/ghnet"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/sourcecheck"
	"github.com/lonelyman0108/ferry/internal/store"
)

// 官方来源仓库默认配置。
const (
	OfficialRepoName     = "官方仓库"
	OfficialRepoURL      = "https://github.com/lonelyman0108/ferry-hub"
	OfficialRepoIndexURL = "https://raw.githubusercontent.com/lonelyman0108/ferry-hub/main/index.json"
	officialSeededKey    = "repos.official_seeded"
)

type repoCachedData struct {
	Items []repoCachedItem `json:"items"`
}

type repoCachedItem struct {
	sourcecheck.HubIndexItem
	IconData   string              `json:"icon_data,omitempty"`
	Source     *source.Doc         `json:"source,omitempty"`
	Violations []sourcecheck.Issue `json:"violations,omitempty"`
	Warnings   []sourcecheck.Issue `json:"warnings,omitempty"`
	Hosts      []string            `json:"hosts,omitempty"`
	ProbeHost  string              `json:"probe_host,omitempty"`
	ReadmeURL  string              `json:"readme_url,omitempty"`
	RawURL     string              `json:"raw_url,omitempty"`
	FetchError string              `json:"fetch_error,omitempty"`
}

type repoItemView struct {
	Key           string              `json:"key"`
	Name          string              `json:"name"`
	Description   string              `json:"description,omitempty"`
	Icon          string              `json:"icon,omitempty"`
	Version       int                 `json:"version"`
	Author        string              `json:"author,omitempty"`
	Homepage      string              `json:"homepage,omitempty"`
	Tags          []string            `json:"tags,omitempty"`
	Path          string              `json:"path"`
	SHA256        string              `json:"sha256"`
	ReadmeURL     string              `json:"readme_url,omitempty"`
	RawURL        string              `json:"raw_url,omitempty"`
	Source        *source.Doc         `json:"source,omitempty"`
	Violations    []sourcecheck.Issue `json:"violations,omitempty"`
	Warnings      []sourcecheck.Issue `json:"warnings,omitempty"`
	Hosts         []string            `json:"hosts,omitempty"`
	ProbeHost     string              `json:"probe_host,omitempty"`
	FetchError    string              `json:"fetch_error,omitempty"`
	Status        string              `json:"status"`
	ExistingID    uint                `json:"existing_id,omitempty"`
	LocalVersion  int                 `json:"local_version,omitempty"`
	LocalModified bool                `json:"local_modified"`
	LocalSource   *source.Doc         `json:"local_source,omitempty"`
}

type repoView struct {
	ID            uint           `json:"id"`
	Name          string         `json:"name"`
	URL           string         `json:"url"`
	IndexURL      string         `json:"index_url"`
	Enabled       bool           `json:"enabled"`
	Official      bool           `json:"official"`
	GitHubURL     bool           `json:"github_url"`
	LastFetchedAt *time.Time     `json:"last_fetched_at,omitempty"`
	LastError     string         `json:"last_error,omitempty"`
	Items         []repoItemView `json:"items"`
}

type repoInput struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// ResolveRepoIndexURL 校验仓库地址并换算为 index.json 的拉取地址。
// 支持 GitHub 仓库地址（https://github.com/<owner>/<repo>[/tree/<ref>]）或任意以 .json 结尾的 HTTP(S) 链接。
func ResolveRepoIndexURL(rawURL string) (cleanURL string, indexURL string, err error) {
	rawURL = strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if rawURL == "" {
		return "", "", errors.New("请填写仓库地址")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("仓库地址仅支持不含查询参数的 http:// 或 https:// 链接")
	}

	if strings.EqualFold(u.Hostname(), "github.com") {
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) < 2 || segs[0] == "" || segs[1] == "" {
			return "", "", errors.New("GitHub 仓库地址须形如 https://github.com/<owner>/<repo>")
		}
		owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
		switch {
		case len(segs) == 2:
			cleanURL = fmt.Sprintf("https://github.com/%s/%s", owner, repo)
			indexURL = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/main/index.json", owner, repo)
			return cleanURL, indexURL, nil
		case len(segs) >= 4 && segs[2] == "tree":
			ref := segs[3]
			sub := strings.Join(segs[4:], "/")
			cleanURL = fmt.Sprintf("https://github.com/%s/%s/tree/%s", owner, repo, ref)
			if sub != "" {
				cleanURL += "/" + sub
				indexURL = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s/index.json", owner, repo, ref, sub)
			} else {
				indexURL = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/index.json", owner, repo, ref)
			}
			return cleanURL, indexURL, nil
		case len(segs) >= 5 && segs[2] == "blob" && strings.HasSuffix(segs[len(segs)-1], ".json"):
			ref := segs[3]
			sub := strings.Join(segs[4:], "/")
			cleanURL = u.String()
			indexURL = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", owner, repo, ref, sub)
			return cleanURL, indexURL, nil
		default:
			return "", "", errors.New("GitHub 仓库地址须形如 https://github.com/<owner>/<repo> 或指向 index.json")
		}
	}

	if !strings.HasSuffix(strings.ToLower(u.Path), ".json") {
		return "", "", errors.New("非 GitHub 仓库请填写指向 index.json 的完整地址")
	}
	return u.String(), u.String(), nil
}

// buildSourceReadmeURL 根据仓库地址与来源相对路径推算说明文档 README.md 的网页地址。
func buildSourceReadmeURL(repoURL, indexURL, itemPath string) string {
	dir := path.Dir(strings.TrimPrefix(itemPath, "/"))
	if dir == "." || dir == "" {
		return ""
	}
	u, err := url.Parse(repoURL)
	if err == nil && strings.EqualFold(u.Hostname(), "github.com") {
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) >= 2 {
			owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
			ref := "main"
			if len(segs) >= 4 && (segs[2] == "tree" || segs[2] == "blob") {
				ref = segs[3]
			}
			return fmt.Sprintf("https://github.com/%s/%s/blob/%s/%s/README.md", owner, repo, ref, dir)
		}
	}
	if resolved, err := resolveRelativeURL(indexURL, path.Join(dir, "README.md")); err == nil {
		return resolved
	}
	return ""
}

func resolveRelativeURL(baseURL, relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", errors.New("相对路径为空")
	}
	if strings.Contains(relPath, "://") || strings.HasPrefix(relPath, "//") {
		return "", errors.New("仓库内路径不允许使用外部地址")
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	baseDir := path.Dir(base.Path)
	cleaned := path.Clean("/" + strings.TrimPrefix(relPath, "/"))
	out := *base
	out.Path = path.Join(baseDir, strings.TrimPrefix(cleaned, "/"))
	out.RawQuery = ""
	out.Fragment = ""
	return out.String(), nil
}

func (s *Server) ensureOfficialRepo(ctx context.Context) error {
	db := s.store().DB.WithContext(ctx)
	var count int64
	if err := db.Model(&store.Repo{}).Where("official = ?", true).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	var seeded store.Setting
	err := db.Where(map[string]any{"key": officialSeededKey}).First(&seeded).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	repoURL := OfficialRepoURL
	indexURL := OfficialRepoIndexURL
	if s.officialRepoIndexURL != "" {
		indexURL = s.officialRepoIndexURL
	}
	repo := store.Repo{
		Name:     OfficialRepoName,
		URL:      repoURL,
		IndexURL: indexURL,
		Enabled:  true,
		Official: true,
	}
	if err := db.Create(&repo).Error; err != nil && !errors.Is(err, gorm.ErrDuplicatedKey) {
		return err
	}
	_ = db.Save(&store.Setting{Key: officialSeededKey, Value: "1", UpdatedAt: time.Now()}).Error
	return nil
}

// refreshRepo 仅拉取轻量的 index.json 并更新缓存，不串行拉取每条来源的 source.json 与图标；
// 单条来源的详情在预览、导入或对比时按需拉取并回填缓存。返回索引是否有更新以及更新前各条目的版本号。
func (s *Server) refreshRepo(ctx context.Context, repo *store.Repo, force bool) (changed bool, prevVersions map[string]int, err error) {
	prevVersions = map[string]int{}
	prevByKeySHA := map[string]repoCachedItem{}
	if repo.CachedIndex != "" {
		var prev repoCachedData
		if json.Unmarshal([]byte(repo.CachedIndex), &prev) == nil {
			for _, it := range prev.Items {
				if it.Key != "" {
					prevVersions[it.Key] = it.Version
				}
				if it.Key != "" && it.SHA256 != "" && it.Source != nil && it.FetchError == "" {
					prevByKeySHA[it.Key+"@"+strings.ToLower(it.SHA256)] = it
				}
			}
		}
	}

	client, err := s.githubClient(ctx, 12*time.Second)
	if err != nil {
		return false, prevVersions, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, repo.IndexURL, nil)
	if err != nil {
		return false, prevVersions, err
	}
	if !force && repo.ETag != "" && repo.CachedIndex != "" {
		req.Header.Set("If-None-Match", repo.ETag)
	}

	now := s.now()
	resp, err := client.Do(req)
	if err != nil {
		repo.LastFetchedAt = &now
		repo.LastError = store.TruncateUTF8(fmt.Sprintf("拉取仓库索引失败：%v", err), 512)
		_ = s.store().DB.WithContext(ctx).Save(repo).Error
		return false, prevVersions, errors.New(repo.LastError)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && repo.CachedIndex != "" {
		repo.LastFetchedAt = &now
		repo.LastError = ""
		return false, prevVersions, s.store().DB.WithContext(ctx).Save(repo).Error
	}
	if resp.StatusCode != http.StatusOK {
		repo.LastFetchedAt = &now
		repo.LastError = store.TruncateUTF8(fmt.Sprintf("拉取仓库索引失败：HTTP %d", resp.StatusCode), 512)
		_ = s.store().DB.WithContext(ctx).Save(repo).Error
		return false, prevVersions, errors.New(repo.LastError)
	}

	rawIdx, err := io.ReadAll(io.LimitReader(resp.Body, source.MaxImportBytes+1))
	if err != nil {
		repo.LastFetchedAt = &now
		repo.LastError = store.TruncateUTF8(fmt.Sprintf("读取仓库索引失败：%v", err), 512)
		_ = s.store().DB.WithContext(ctx).Save(repo).Error
		return false, prevVersions, errors.New(repo.LastError)
	}
	if len(rawIdx) > source.MaxImportBytes {
		repo.LastFetchedAt = &now
		repo.LastError = fmt.Sprintf("仓库索引超过 %d KB", source.MaxImportBytes>>10)
		_ = s.store().DB.WithContext(ctx).Save(repo).Error
		return false, prevVersions, errors.New(repo.LastError)
	}

	var idx sourcecheck.HubIndex
	if err := json.Unmarshal(rawIdx, &idx); err != nil || idx.Format != source.EnvelopeFormat {
		repo.LastFetchedAt = &now
		repo.LastError = "仓库 index.json 格式无效，须为 format: 1"
		_ = s.store().DB.WithContext(ctx).Save(repo).Error
		return false, prevVersions, errors.New(repo.LastError)
	}

	cached := repoCachedData{
		Items: make([]repoCachedItem, 0, len(idx.Sources)),
	}
	for _, entry := range idx.Sources {
		cacheKey := entry.Key + "@" + strings.ToLower(entry.SHA256)
		if !force {
			if hit, ok := prevByKeySHA[cacheKey]; ok {
				hit.HubIndexItem = entry
				hit.ReadmeURL = buildSourceReadmeURL(repo.URL, repo.IndexURL, entry.Path)
				if rawURL, rerr := resolveRelativeURL(repo.IndexURL, entry.Path); rerr == nil {
					hit.RawURL = rawURL
				}
				cached.Items = append(cached.Items, hit)
				continue
			}
		}
		ci := repoCachedItem{
			HubIndexItem: entry,
			ReadmeURL:    buildSourceReadmeURL(repo.URL, repo.IndexURL, entry.Path),
		}
		if strings.HasPrefix(entry.Icon, "data:") {
			ci.IconData = entry.Icon
		}
		rawSourceURL, rerr := resolveRelativeURL(repo.IndexURL, entry.Path)
		if rerr != nil {
			ci.FetchError = fmt.Sprintf("来源路径无效：%v", rerr)
		} else {
			ci.RawURL = rawSourceURL
		}
		cached.Items = append(cached.Items, ci)
	}

	encodedCache, err := json.Marshal(cached)
	if err != nil {
		return false, prevVersions, err
	}
	repo.CachedIndex = string(encodedCache)
	repo.ETag = strings.TrimSpace(resp.Header.Get("ETag"))
	repo.LastFetchedAt = &now
	repo.LastError = ""
	if err := s.store().DB.WithContext(ctx).Save(repo).Error; err != nil {
		return false, prevVersions, err
	}
	return true, prevVersions, nil
}

// fetchRepoItem 按需拉取仓库中单条来源的 source.json 与图标，校验摘要与规则后写回缓存。
func (s *Server) fetchRepoItem(ctx context.Context, repo *store.Repo, key string, force bool) (repoCachedItem, bool, error) {
	if repo.CachedIndex == "" {
		return repoCachedItem{}, false, nil
	}
	var cached repoCachedData
	if err := json.Unmarshal([]byte(repo.CachedIndex), &cached); err != nil {
		return repoCachedItem{}, false, nil
	}
	idx := -1
	for i := range cached.Items {
		if cached.Items[i].Key == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		return repoCachedItem{}, false, nil
	}
	ci := cached.Items[idx]
	if !force && ci.Source != nil && ci.FetchError == "" {
		return ci, true, nil
	}

	ci.FetchError = ""
	ci.Source = nil
	ci.Violations = nil
	ci.Warnings = nil
	ci.Hosts = nil
	ci.ProbeHost = ""

	rawSourceURL := ci.RawURL
	if rawSourceURL == "" {
		resolved, err := resolveRelativeURL(repo.IndexURL, ci.Path)
		if err != nil {
			ci.FetchError = fmt.Sprintf("来源路径无效：%v", err)
			cached.Items[idx] = ci
			s.saveRepoCache(ctx, repo, cached)
			return ci, true, nil
		}
		rawSourceURL = resolved
		ci.RawURL = rawSourceURL
	}

	client, err := s.githubClient(ctx, 12*time.Second)
	if err != nil {
		return repoCachedItem{}, true, err
	}
	srcBytes, err := fetchLimitedBytes(ctx, client, rawSourceURL, source.MaxImportBytes)
	if err != nil {
		ci.FetchError = fmt.Sprintf("拉取来源定义失败：%v", err)
		cached.Items[idx] = ci
		s.saveRepoCache(ctx, repo, cached)
		return ci, true, nil
	}
	sum := sha256.Sum256(srcBytes)
	gotSHA := hex.EncodeToString(sum[:])
	if ci.SHA256 != "" && !strings.EqualFold(gotSHA, strings.TrimSpace(ci.SHA256)) {
		ci.FetchError = "source.json 的 SHA-256 摘要与 index.json 不一致"
		cached.Items[idx] = ci
		s.saveRepoCache(ctx, repo, cached)
		return ci, true, nil
	}

	env, err := source.DecodeSingleEnvelope(srcBytes)
	if err != nil {
		ci.FetchError = fmt.Sprintf("解析来源定义失败：%v", err)
		cached.Items[idx] = ci
		s.saveRepoCache(ctx, repo, cached)
		return ci, true, nil
	}
	if err := env.Source.Validate(); err != nil {
		ci.FetchError = err.Error()
		cached.Items[idx] = ci
		s.saveRepoCache(ctx, repo, cached)
		return ci, true, nil
	}

	iconData := env.Source.Icon
	if iconData == "" && ci.Icon != "" {
		if strings.HasPrefix(ci.Icon, "data:") {
			iconData = ci.Icon
		} else if iconURL, err := resolveRelativeURL(repo.IndexURL, ci.Icon); err == nil {
			if mime, ok := source.IconMIMEByExt(path.Ext(ci.Icon)); ok {
				if iconBytes, err := fetchLimitedBytes(ctx, client, iconURL, source.MaxIconBytes); err == nil {
					if encoded, err := source.EncodeIconBytes(mime, iconBytes); err == nil {
						iconData = encoded
					}
				}
			}
		}
	}
	if iconData != "" {
		env.Source.Icon = iconData
		ci.IconData = iconData
	}

	rep := sourcecheck.Check(env.Source)
	ci.Source = &env.Source
	ci.Violations = rep.Violations
	ci.Warnings = rep.Warnings
	ci.Hosts = rep.Hosts
	ci.ProbeHost = rep.ProbeHost
	cached.Items[idx] = ci
	s.saveRepoCache(ctx, repo, cached)
	return ci, true, nil
}

func (s *Server) saveRepoCache(ctx context.Context, repo *store.Repo, cached repoCachedData) {
	if encoded, err := json.Marshal(cached); err == nil {
		repo.CachedIndex = string(encoded)
		_ = s.store().DB.WithContext(ctx).Model(&store.Repo{}).Where("id = ?", repo.ID).Update("cached_index", repo.CachedIndex).Error
	}
}

// checkRepoUpdates 低频检查已启用仓库的 index.json 更新（基于 ETag）；
// 发现已导入来源有更高版本时仅发布 repo.update_available 事件，绝不自动覆盖本地来源。
func (s *Server) checkRepoUpdates(ctx context.Context) error {
	db := s.store().DB.WithContext(ctx)
	var repos []store.Repo
	if err := db.Where("enabled = ?", true).Order("id").Find(&repos).Error; err != nil {
		return err
	}
	if len(repos) == 0 {
		return nil
	}
	var imported []store.Source
	if err := db.Select([]string{"id", "key", "name", "origin_repo_id", "origin_version"}).
		Where("origin_repo_id IS NOT NULL").Find(&imported).Error; err != nil {
		return err
	}
	byRepo := map[uint][]store.Source{}
	for _, src := range imported {
		if src.OriginRepoID != nil {
			byRepo[*src.OriginRepoID] = append(byRepo[*src.OriginRepoID], src)
		}
	}

	for i := range repos {
		if err := ctx.Err(); err != nil {
			return err
		}
		repo := &repos[i]
		changed, prevVersions, err := s.refreshRepo(ctx, repo, false)
		if err != nil {
			slog.Warn("后台检查仓库索引失败", "repo", repo.Name, "err", err)
			continue
		}
		if !changed || len(byRepo[repo.ID]) == 0 {
			continue
		}
		var cached repoCachedData
		if json.Unmarshal([]byte(repo.CachedIndex), &cached) != nil {
			continue
		}
		newVersions := make(map[string]int, len(cached.Items))
		for _, it := range cached.Items {
			newVersions[it.Key] = it.Version
		}
		now := s.now()
		for _, src := range byRepo[repo.ID] {
			newVer := newVersions[src.Key]
			if newVer > src.OriginVersion && newVer > prevVersions[src.Key] {
				s.Bus.Publish(events.Event{
					Type:       events.RepoUpdateAvailable,
					At:         now,
					SourceID:   src.ID,
					SourceKey:  src.Key,
					SourceName: src.Name,
					Subject:    repo.Name,
					Detail:     fmt.Sprintf("来源仓库「%s」中的「%s」有新版本可用（%d → %d）", repo.Name, src.Name, src.OriginVersion, newVer),
				})
			}
		}
	}
	return nil
}

func fetchLimitedBytes(ctx context.Context, client *http.Client, targetURL string, maxBytes int) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("内容超过 %d KB", maxBytes>>10)
	}
	return data, nil
}

func buildRepoItemView(repo store.Repo, ci repoCachedItem, localByKey map[string]store.Source) repoItemView {
	iv := repoItemView{
		Key:         ci.Key,
		Name:        ci.Name,
		Description: ci.Description,
		Icon:        ci.IconData,
		Version:     ci.Version,
		Author:      ci.Author,
		Homepage:    ci.Homepage,
		Tags:        ci.Tags,
		Path:        ci.Path,
		SHA256:      ci.SHA256,
		ReadmeURL:   ci.ReadmeURL,
		RawURL:      ci.RawURL,
		Source:      ci.Source,
		Violations:  ci.Violations,
		Warnings:    ci.Warnings,
		Hosts:       ci.Hosts,
		ProbeHost:   ci.ProbeHost,
		FetchError:  ci.FetchError,
		Status:      "not_imported",
	}
	if local, ok := localByKey[ci.Key]; ok {
		localDoc := source.FromModel(local)
		localHash := source.HashDoc(localDoc)
		iv.ExistingID = local.ID
		iv.LocalVersion = local.OriginVersion
		iv.LocalModified = local.OriginHash != "" && localHash != local.OriginHash

		fromThisRepo := local.OriginRepoID != nil && *local.OriginRepoID == repo.ID
		var hasNewerVersion bool
		if ci.Source != nil {
			remoteDiffers := source.HashDoc(*ci.Source) != localHash
			hasNewerVersion = ci.Version > local.OriginVersion && remoteDiffers
		} else {
			hasNewerVersion = ci.Version > local.OriginVersion && (fromThisRepo || local.OriginVersion > 0)
		}
		switch {
		case hasNewerVersion:
			iv.Status = "update_available"
			iv.LocalSource = &localDoc
		case iv.LocalModified:
			iv.Status = "local_modified"
			iv.LocalSource = &localDoc
		default:
			iv.Status = "imported"
		}
	}
	return iv
}

func (s *Server) buildRepoView(repo store.Repo, localByKey map[string]store.Source) repoView {
	u, _ := url.Parse(repo.IndexURL)
	gh := u != nil && ghnet.IsGitHubHost(u.Hostname())
	v := repoView{
		ID:            repo.ID,
		Name:          repo.Name,
		URL:           repo.URL,
		IndexURL:      repo.IndexURL,
		Enabled:       repo.Enabled,
		Official:      repo.Official,
		GitHubURL:     gh,
		LastFetchedAt: repo.LastFetchedAt,
		LastError:     repo.LastError,
		Items:         []repoItemView{},
	}
	if repo.CachedIndex == "" {
		return v
	}
	var cached repoCachedData
	if json.Unmarshal([]byte(repo.CachedIndex), &cached) != nil {
		return v
	}
	for _, ci := range cached.Items {
		v.Items = append(v.Items, buildRepoItemView(repo, ci, localByKey))
	}
	return v
}

func (s *Server) handleGetRepoItem(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	if key == "" {
		writeError(w, http.StatusBadRequest, "来源标识不能为空")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var repo store.Repo
	if err := db.First(&repo, id).Error; err != nil {
		s.writeFindError(w, r, err, "仓库不存在")
		return
	}
	if repo.CachedIndex == "" && repo.Enabled {
		_, _, _ = s.refreshRepo(r.Context(), &repo, false)
	}
	force := r.URL.Query().Get("refresh") == "1"
	ci, found, err := s.fetchRepoItem(r.Context(), &repo, key, force)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "仓库中不存在该来源")
		return
	}
	localByKey := map[string]store.Source{}
	if local, err := source.LoadByKey(r.Context(), s.store().DB, key); err == nil {
		localByKey[local.Key] = local
	}
	writeJSON(w, http.StatusOK, buildRepoItemView(repo, ci, localByKey))
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	if err := s.ensureOfficialRepo(r.Context()); err != nil {
		s.internalError(w, r, err)
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var repos []store.Repo
	if err := db.Order("official DESC, id ASC").Find(&repos).Error; err != nil {
		s.internalError(w, r, err)
		return
	}

	forceRefresh := r.URL.Query().Get("refresh") == "1"
	for i := range repos {
		if repos[i].Enabled && (forceRefresh || repos[i].LastFetchedAt == nil) {
			_, _, _ = s.refreshRepo(r.Context(), &repos[i], forceRefresh)
		}
	}

	localSources, err := source.LoadAll(r.Context(), s.store().DB)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	localByKey := make(map[string]store.Source, len(localSources))
	for _, src := range localSources {
		localByKey[src.Key] = src
	}

	out := make([]repoView, 0, len(repos))
	for _, repo := range repos {
		out = append(out, s.buildRepoView(repo, localByKey))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	var in repoInput
	if !decodeJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 64 {
		writeError(w, http.StatusBadRequest, "名称不能为空，且不超过 64 个字符")
		return
	}
	cleanURL, indexURL, err := ResolveRepoIndexURL(in.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	repo := store.Repo{
		Name:     name,
		URL:      cleanURL,
		IndexURL: indexURL,
		Enabled:  enabled,
		Official: false,
	}
	if err := s.store().DB.WithContext(r.Context()).Create(&repo).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			writeError(w, http.StatusConflict, "同名仓库已存在")
			return
		}
		s.internalError(w, r, err)
		return
	}

	if repo.Enabled {
		_, _, _ = s.refreshRepo(r.Context(), &repo, true)
	}
	s.audit(r, identityFrom(r.Context()).actor(), "repo.create", "repo:"+repo.Name, repo.URL)

	localSources, _ := source.LoadAll(r.Context(), s.store().DB)
	localByKey := map[string]store.Source{}
	for _, src := range localSources {
		localByKey[src.Key] = src
	}
	writeJSON(w, http.StatusCreated, s.buildRepoView(repo, localByKey))
}

func (s *Server) handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	var in repoInput
	if !decodeJSON(w, r, &in) {
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var repo store.Repo
	if err := db.First(&repo, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeError(w, http.StatusNotFound, "仓库不存在")
			return
		}
		s.internalError(w, r, err)
		return
	}

	urlChanged := false
	if !repo.Official {
		if name := strings.TrimSpace(in.Name); name != "" {
			if len(name) > 64 {
				writeError(w, http.StatusBadRequest, "名称不超过 64 个字符")
				return
			}
			repo.Name = name
		}
		if strings.TrimSpace(in.URL) != "" {
			cleanURL, indexURL, err := ResolveRepoIndexURL(in.URL)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if repo.IndexURL != indexURL {
				urlChanged = true
				repo.URL = cleanURL
				repo.IndexURL = indexURL
				repo.ETag = ""
				repo.CachedIndex = ""
			}
		}
	}
	if in.Enabled != nil {
		repo.Enabled = *in.Enabled
	}

	if err := db.Save(&repo).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			writeError(w, http.StatusConflict, "同名仓库已存在")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if repo.Enabled && (urlChanged || repo.LastFetchedAt == nil) {
		_, _, _ = s.refreshRepo(r.Context(), &repo, true)
	}
	s.audit(r, identityFrom(r.Context()).actor(), "repo.update", "repo:"+repo.Name, fmt.Sprintf("enabled=%v", repo.Enabled))

	localSources, _ := source.LoadAll(r.Context(), s.store().DB)
	localByKey := map[string]store.Source{}
	for _, src := range localSources {
		localByKey[src.Key] = src
	}
	writeJSON(w, http.StatusOK, s.buildRepoView(repo, localByKey))
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var repo store.Repo
	if err := db.First(&repo, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeError(w, http.StatusNotFound, "仓库不存在")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if repo.Official {
		writeError(w, http.StatusBadRequest, "官方仓库不可删除，如不需要可停用")
		return
	}
	if err := db.Model(&store.Source{}).Where("origin_repo_id = ?", repo.ID).Update("origin_repo_id", nil).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := db.Delete(&repo).Error; err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, identityFrom(r.Context()).actor(), "repo.delete", "repo:"+repo.Name, repo.URL)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRefreshRepo(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "ID 不合法")
		return
	}
	db := s.store().DB.WithContext(r.Context())
	var repo store.Repo
	if err := db.First(&repo, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeError(w, http.StatusNotFound, "仓库不存在")
			return
		}
		s.internalError(w, r, err)
		return
	}
	_, _, _ = s.refreshRepo(r.Context(), &repo, true)

	localSources, _ := source.LoadAll(r.Context(), s.store().DB)
	localByKey := map[string]store.Source{}
	for _, src := range localSources {
		localByKey[src.Key] = src
	}
	writeJSON(w, http.StatusOK, s.buildRepoView(repo, localByKey))
}
