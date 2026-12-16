package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// latestReleaseAPI 用 var 是为了本地验证时可以临时指向 mock。
var latestReleaseAPI = "https://api.github.com/repos/wmej/GuatNet/releases/latest"

// ghProxyBases 是第三方 GitHub 加速代理的地址（按顺序尝试）。
// 它们不是 GitHub 官方服务；检查更新和下载会优先经过这里，
// 全部不可用时回退 GitHub 直连。用 var 方便单测替换。
var ghProxyBases = []string{"https://gh-proxy.com", "https://gh-proxy.org"}

// updateChannelGitHub 是直连 GitHub 的通道标识；
// 加速代理通道用代理域名标识（如 gh-proxy.com）。
const updateChannelGitHub = "github"

// 每个更新源单次请求的超时。最坏情况下要依次尝试两个代理和 GitHub 直连。
const updateCheckAttemptTimeout = 5 * time.Second

var (
	updateHTTP = &http.Client{Timeout: 8 * time.Second}

	// downloadHTTP 只允许重定向到白名单里的 GitHub 域名，避免"校验了初始地址，
	// 却被 302 带到别处"。
	downloadHTTP = &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("重定向次数过多")
			}
			if !isAllowedDownloadURL(req.URL.String()) {
				return fmt.Errorf("拒绝重定向到不允许的地址：%s", req.URL.Hostname())
			}
			return nil
		},
	}
)

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	// GitHub Release API 为每个上传的资产计算的摘要，形如 "sha256:<hex>"。
	Digest string `json:"digest"`
}

type releaseInfo struct {
	TagName string         `json:"tag_name"`
	Assets  []releaseAsset `json:"assets"`
}

// fetchReleaseFromURL 从一个更新接口地址读取发布信息。
// GitHub 官方 API 和 gh-proxy 转发的 API 返回的是同一种 JSON。
func fetchReleaseFromURL(ctx context.Context, u string) (releaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	// GitHub API 要求带 User-Agent，否则直接 403
	req.Header.Set("User-Agent", "GuatNet/"+appVersion)
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := updateHTTP.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("更新接口返回 HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return releaseInfo{}, err
	}

	var rel releaseInfo
	if err := json.Unmarshal(body, &rel); err != nil {
		return releaseInfo{}, fmt.Errorf("解析更新接口返回失败: %w", err)
	}
	return rel, nil
}

// fetchLatestRelease 问 GitHub 要最新的正式版（不含草稿和预发布）。
func fetchLatestRelease() (releaseInfo, error) {
	return fetchReleaseFromURL(context.Background(), latestReleaseAPI)
}

// updateSource 是一条检查更新的线路。
type updateSource struct {
	channel string
	url     string
}

// updateSources 返回按尝试顺序排列的更新线路：先第三方加速代理，最后 GitHub 直连。
func updateSources() []updateSource {
	sources := make([]updateSource, 0, len(ghProxyBases)+1)
	for _, base := range ghProxyBases {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if base == "" {
			continue
		}
		channel := base
		if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
			channel = strings.ToLower(u.Hostname())
		}
		sources = append(sources, updateSource{channel: channel, url: base + "/" + latestReleaseAPI})
	}
	return append(sources, updateSource{channel: updateChannelGitHub, url: latestReleaseAPI})
}

func updateChannelName(channel string) string {
	if channel == updateChannelGitHub {
		return "GitHub 直连"
	}
	return "gh-proxy 加速（" + channel + "）"
}

// fetchUpdateRelease 依次尝试加速代理和 GitHub 直连，返回发布信息与命中的通道。
// 每个源单独限时，避免某个源挂住导致整个检查耗时过长。
func fetchUpdateRelease() (releaseInfo, string, error) {
	var failures []string
	for _, src := range updateSources() {
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckAttemptTimeout)
		rel, err := fetchReleaseFromURL(ctx, src.url)
		cancel()

		if err == nil && rel.TagName != "" {
			return rel, src.channel, nil
		}
		if err == nil {
			err = fmt.Errorf("返回内容缺少 tag_name")
		}
		failures = append(failures, updateChannelName(src.channel)+": "+err.Error())
	}
	if len(failures) == 0 {
		return releaseInfo{}, "", fmt.Errorf("没有可用的更新源")
	}
	return releaseInfo{}, "", fmt.Errorf("所有更新源都失败：%s", strings.Join(failures, "；"))
}

// parseVersion 把 v1.2.3 / 1.2.3 拆成数字段；带 -beta 这类后缀的只看主段。
func parseVersion(s string) ([]int, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return nil, false
	}

	parts := strings.Split(s, ".")
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		nums[i] = n
	}
	return nums, true
}

// isNewerVersion 逐段按数字比较，缺位按 0 处理：1.0.10 > 1.0.9。
// 两边有任何一边解析不了就当作没有新版本，避免异常 tag 误弹提示。
func isNewerVersion(current, latest string) bool {
	cur, ok1 := parseVersion(current)
	lat, ok2 := parseVersion(latest)
	if !ok1 || !ok2 {
		return false
	}

	n := len(cur)
	if len(lat) > n {
		n = len(lat)
	}
	for i := 0; i < n; i++ {
		var a, b int
		if i < len(cur) {
			a = cur[i]
		}
		if i < len(lat) {
			b = lat[i]
		}
		if b != a {
			return b > a
		}
	}
	return false
}

// describeUpdateError 给界面一句能看懂的原因。
func describeUpdateError(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "解析更新接口") || strings.Contains(msg, "缺少 tag_name"):
		return "更新服务返回内容异常，请稍后再试"
	case strings.Contains(msg, "403") || strings.Contains(msg, "429"):
		return "更新服务限流或拒绝访问，请稍后再试"
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "连接 GitHub 或加速代理超时（校园网可能无法访问）"
	default:
		return "无法连接 GitHub 或加速代理（校园网可能无法访问）"
	}
}

// CheckForUpdate 检查最新 Release。
// manual 为 true 时，失败原因会显示在界面上；启动检查失败则保持静默。
func (a *App) CheckForUpdate(manual bool) {
	if !a.st.beginUpdateCheck() {
		return
	}

	go func() {
		rel, channel, err := fetchUpdateRelease()
		if err != nil {
			a.st.finishUpdateCheck("", "", nil, "", false, describeUpdateError(err), manual)
			a.log.Info("检查更新失败：%s", maskSecrets(err.Error()))
			return
		}

		latest := strings.TrimPrefix(strings.TrimPrefix(rel.TagName, "v"), "V")
		newer := isNewerVersion(appVersion, rel.TagName)
		_, downloadURL, digest := pickSetupAsset(rel)
		if newer && downloadURL == "" {
			a.log.Warn("新版本 %s（%s）没有找到安装包资产，无法应用内更新", latest, updateChannelName(channel))
		}
		if newer && downloadURL != "" && digest == "" {
			a.log.Warn("新版本 %s 的安装包没有 SHA-256 摘要，应用内更新无法校验，需要手动下载", latest)
		}

		var urls []string
		if downloadURL != "" {
			urls = buildDownloadCandidates(downloadURL)
		}
		a.st.finishUpdateCheck(latest, channel, urls, digest, newer, "", manual)
		if newer {
			a.log.Info("发现新版本 %s（当前 %s，来源：%s）", latest, appVersion, updateChannelName(channel))
		} else {
			a.log.Info("已是最新版本 %s（来源：%s）", appVersion, updateChannelName(channel))
		}
	}()
}

// startupUpdateDelay 启动后多久查一次更新。
// 只等 3 秒：够窗口初始化，又能让用户在还盯着屏幕时就看到提示。
const startupUpdateDelay = 3 * time.Second

// scheduleStartupUpdateCheck 启动后查一次，不轮询、不重试。
func (a *App) scheduleStartupUpdateCheck() {
	time.Sleep(startupUpdateDelay)
	a.CheckForUpdate(false)
}

// pickSetupAsset 从 Release 资产里挑出安装包，连同 GitHub 给的 SHA-256 摘要。
func pickSetupAsset(rel releaseInfo) (name, downloadURL, digest string) {
	for _, a := range rel.Assets {
		if !strings.HasSuffix(strings.ToLower(a.Name), "setup.exe") {
			continue
		}
		if !isAllowedDownloadURL(a.BrowserDownloadURL) {
			continue
		}
		return a.Name, a.BrowserDownloadURL, strings.TrimSpace(a.Digest)
	}
	return "", "", ""
}

func githubDownloadHost(host string) bool {
	switch strings.ToLower(host) {
	case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return false
}

func isGhProxyHost(host string) bool {
	for _, base := range ghProxyBases {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		if u, err := url.Parse(base); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	return false
}

func isAllowedDownloadURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.User != nil || p.Port() != "" {
		return false
	}
	host := strings.ToLower(p.Hostname())
	return githubDownloadHost(host) || isGhProxyHost(host)
}

// buildDownloadCandidates 为 GitHub 的安装包直链生成下载候选：
// 先按顺序尝试 gh-proxy 加速地址，最后回退 GitHub 直连。
func buildDownloadCandidates(assetURL string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(u string) {
		if u != "" && !seen[u] && isAllowedDownloadURL(u) {
			seen[u] = true
			out = append(out, u)
		}
	}
	if p, err := url.Parse(assetURL); err == nil && githubDownloadHost(p.Hostname()) {
		for _, base := range ghProxyBases {
			base = strings.TrimRight(strings.TrimSpace(base), "/")
			if base == "" {
				continue
			}
			add(base + "/" + assetURL)
		}
	}
	add(assetURL)
	return out
}

// parseSHA256Digest 解析 GitHub 资产的 digest 字段（"sha256:<64 位 hex>"）。
func parseSHA256Digest(digest string) (string, error) {
	alg, val, ok := strings.Cut(strings.TrimSpace(digest), ":")
	if !ok || !strings.EqualFold(alg, "sha256") {
		return "", fmt.Errorf("不支持的摘要格式")
	}
	val = strings.ToLower(strings.TrimSpace(val))
	if len(val) != sha256.Size*2 {
		return "", fmt.Errorf("摘要长度不正确")
	}
	if _, err := hex.DecodeString(val); err != nil {
		return "", fmt.Errorf("摘要不是合法的十六进制")
	}
	return val, nil
}

// fileSHA256 计算文件摘要（小写 hex）。安装包只有几 MB，直接读完即可。
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type progressReader struct {
	r     io.Reader
	total int64
	read  int64
	last  int
	st    *AppState
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.read += int64(n)
		if p.total > 0 {
			pct := int(p.read * 100 / p.total)
			if pct >= p.last+2 || pct == 100 {
				p.last = pct
				p.st.setUpdateProgress(pct)
			}
		}
	}
	return n, err
}

// downloadFromURL 从单个地址下载安装包并校验 SHA-256，返回临时文件路径。
func downloadFromURL(rawURL, expected string, st *AppState) (string, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "GuatNet/"+appVersion)

	resp, err := downloadHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}

	name := "GuatNet-update-setup.exe"
	if u, err := url.Parse(rawURL); err == nil {
		if base := filepath.Base(u.Path); strings.HasSuffix(strings.ToLower(base), ".exe") {
			name = base
		}
	}
	path := filepath.Join(os.TempDir(), name)

	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	pr := &progressReader{r: resp.Body, total: resp.ContentLength, last: -2, st: st}
	written, copyErr := io.Copy(f, pr)
	closeErr := f.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(path)
		return "", copyErr
	}
	if written < 1<<20 {
		_ = os.Remove(path)
		return "", fmt.Errorf("下载文件过小（%d 字节）", written)
	}
	sum, err := fileSHA256(path)
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if !strings.EqualFold(sum, expected) {
		_ = os.Remove(path)
		return "", fmt.Errorf("安装包 SHA-256 校验失败")
	}
	return path, nil
}

func downloadSourceLabel(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "下载地址"
}

// downloadToTemp 依次尝试 urls 里的候选地址，把安装包下到临时目录并校验 SHA-256。
// 每个候选都用同一份期望摘要校验；全部失败时返回合并后的错误。
func downloadToTemp(urls []string, digest string, st *AppState) (string, error) {
	expected, err := parseSHA256Digest(digest)
	if err != nil {
		return "", fmt.Errorf("安装包摘要无效：%w", err)
	}
	if len(urls) == 0 {
		return "", fmt.Errorf("没有可用的安装包下载地址")
	}

	var errs []error
	for _, rawURL := range urls {
		st.setUpdateProgress(0)
		path, err := downloadFromURL(rawURL, expected, st)
		if err == nil {
			return path, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", downloadSourceLabel(rawURL), err))
	}
	return "", errors.Join(errs...)
}

func describeDownloadError(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "sha-256") || strings.Contains(msg, "摘要"):
		return "安装包校验失败，已取消更新"
	case strings.Contains(msg, "重定向"):
		return "下载地址异常，已取消更新"
	case strings.Contains(msg, "403") || strings.Contains(msg, "404"):
		return "下载安装包失败：更新源拒绝访问"
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "下载安装包超时（校园网可能无法访问更新源）"
	default:
		return "下载安装包失败（校园网可能无法访问更新源）"
	}
}

// StartUpdateDownload 下载安装包；成功后启动安装程序并退出本程序。
func (a *App) StartUpdateDownload() {
	if !a.st.beginUpdateDownload() {
		return
	}

	go func() {
		urls, digest := a.st.updateDownloadTarget()
		if len(urls) == 0 {
			a.st.finishUpdateDownload("没有可用的安装包，请前往 Releases 手动下载")
			return
		}
		allowed := make([]string, 0, len(urls))
		for _, rawURL := range urls {
			if isAllowedDownloadURL(rawURL) {
				allowed = append(allowed, rawURL)
			}
		}
		if len(allowed) == 0 {
			a.st.finishUpdateDownload("安装包地址异常")
			return
		}
		if digest == "" {
			a.st.finishUpdateDownload("该版本没有提供 SHA-256 摘要，无法校验安装包，请前往 Releases 手动下载")
			a.log.Warn("取消了更新：Release 资产缺少 digest")
			return
		}

		path, err := downloadToTemp(allowed, digest, a.st)
		if err != nil {
			a.st.finishUpdateDownload(describeDownloadError(err))
			a.log.Warn("下载更新失败：%s", maskSecrets(err.Error()))
			return
		}

		if err := exec.Command(path).Start(); err != nil {
			_ = os.Remove(path)
			a.st.finishUpdateDownload("启动安装程序失败")
			a.log.Warn("启动安装程序失败：%s", maskSecrets(err.Error()))
			return
		}

		a.st.finishUpdateDownload("")
		a.log.Info("更新已下载，正在启动安装程序")
		// 先退出，安装包才能覆盖正在运行的 exe
		a.quitApp()
	}()
}
