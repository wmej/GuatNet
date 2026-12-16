package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"1.0.9", "v1.0.10", true},
		{"1.0.10", "v1.0.9", false},
		{"1.0.5", "v1.0.5", false},
		{"1.0", "v1.0.0", false},
		{"1.0.6", "v1.0.6.1", true},
		{"1.0.6", "1.0.6-beta", false},
		{"", "v1.0.6", false},
		{"1.0.6", "", false},
		{"1.0.6", "abc", false},
	}

	for _, c := range cases {
		if got := isNewerVersion(c.cur, c.latest); got != c.want {
			t.Errorf("isNewerVersion(%q, %q) = %v, want %v", c.cur, c.latest, got, c.want)
		}
	}
}

func TestFetchLatestReleaseMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("请求缺少 User-Agent，GitHub 会拒绝")
		}
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9","assets":[
			{"name":"GuatNet-v9.9.9-win-x64-portable.exe","browser_download_url":"https://github.com/wmej/GuatNet/releases/download/v9.9.9/GuatNet-v9.9.9-win-x64-portable.exe"},
			{"name":"GuatNet-v9.9.9-win-x64-setup.exe","browser_download_url":"https://github.com/wmej/GuatNet/releases/download/v9.9.9/GuatNet-v9.9.9-win-x64-setup.exe","digest":"sha256:` + strings.Repeat("a", 64) + `"}
		]}`))
	}))
	defer srv.Close()

	old := latestReleaseAPI
	latestReleaseAPI = srv.URL
	defer func() { latestReleaseAPI = old }()

	rel, err := fetchLatestRelease()
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v9.9.9" {
		t.Fatalf("解析结果异常：%+v", rel)
	}
	name, downloadURL, digest := pickSetupAsset(rel)
	if name != "GuatNet-v9.9.9-win-x64-setup.exe" || !strings.HasPrefix(downloadURL, "https://github.com/") {
		t.Fatalf("未选中安装包：name=%q url=%q", name, downloadURL)
	}
	if digest != "sha256:"+strings.Repeat("a", 64) {
		t.Fatalf("未解析到资产摘要：%q", digest)
	}
	if !isNewerVersion("1.0.6", rel.TagName) {
		t.Fatal("v9.9.9 应判定为新版本")
	}
}

func TestPickSetupAsset(t *testing.T) {
	okURL := "https://github.com/wmej/GuatNet/releases/download/v1/GuatNet-v1-win-x64-setup.exe"
	cases := []struct {
		name string
		rel  releaseInfo
		want string
	}{
		{"无资产", releaseInfo{TagName: "v1.0.0"}, ""},
		{
			"只有绿色版",
			releaseInfo{Assets: []releaseAsset{{
				Name: "GuatNet-v1-win-x64-portable.exe", BrowserDownloadURL: okURL,
			}}},
			"",
		},
		{
			"非白名单地址",
			releaseInfo{Assets: []releaseAsset{{
				Name: "GuatNet-v1-win-x64-setup.exe", BrowserDownloadURL: "https://evil.example/setup.exe",
			}}},
			"",
		},
		{
			"安装包正常",
			releaseInfo{Assets: []releaseAsset{{
				Name: "GuatNet-v1-win-x64-setup.exe", BrowserDownloadURL: okURL,
			}}},
			"GuatNet-v1-win-x64-setup.exe",
		},
	}

	for _, c := range cases {
		got, _, _ := pickSetupAsset(c.rel)
		if got != c.want {
			t.Errorf("%s: pickSetupAsset = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFetchLatestRelease403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	old := latestReleaseAPI
	latestReleaseAPI = srv.URL
	defer func() { latestReleaseAPI = old }()

	if _, err := fetchLatestRelease(); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("应返回 403 错误，实际：%v", err)
	}
}

func TestDownloadToTemp(t *testing.T) {
	payload := make([]byte, 1<<20+1)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	st := newAppState()
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	path, err := downloadToTemp([]string{srv.URL + "/GuatNet-v1-win-x64-setup.exe"}, digest, st)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != int64(len(payload)) {
		t.Fatalf("大小 = %d, want %d", fi.Size(), len(payload))
	}
}

func TestDownloadToTempRejectsTinyFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not an installer"))
	}))
	defer srv.Close()

	dummyDigest := "sha256:" + strings.Repeat("0", 64)
	if _, err := downloadToTemp([]string{srv.URL + "/tiny-setup.exe"}, dummyDigest, newAppState()); err == nil {
		t.Fatal("过小的文件应被拒绝")
	}
}

func TestDownloadToTempRejectsDigestMismatch(t *testing.T) {
	payload := make([]byte, 1<<20+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	name := "GuatNet-test-badhash-setup.exe"
	badDigest := "sha256:" + strings.Repeat("0", 64)
	if _, err := downloadToTemp([]string{srv.URL + "/" + name}, badDigest, newAppState()); err == nil ||
		!strings.Contains(err.Error(), "SHA-256 校验失败") {
		t.Fatalf("应拒绝摘要不匹配的文件，实际：%v", err)
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), name)); !os.IsNotExist(err) {
		t.Fatalf("校验失败的文件应被删除：%v", err)
	}
}

func TestParseSHA256Digest(t *testing.T) {
	hexDigest := strings.Repeat("ab", 32)
	got, err := parseSHA256Digest("sha256:" + hexDigest)
	if err != nil || got != hexDigest {
		t.Fatalf("parseSHA256Digest 正常摘要失败：%q %v", got, err)
	}
	if got, err := parseSHA256Digest("SHA256:" + strings.ToUpper(hexDigest)); err != nil || got != hexDigest {
		t.Fatalf("摘要应忽略大小写：%q %v", got, err)
	}
	for _, bad := range []string{"", "md5:" + hexDigest, "sha256:1234", "sha256:" + strings.Repeat("zz", 32)} {
		if _, err := parseSHA256Digest(bad); err == nil {
			t.Errorf("parseSHA256Digest(%q) 应失败", bad)
		}
	}
}

func TestIsAllowedDownloadURL(t *testing.T) {
	for _, ok := range []string{
		"https://github.com/wmej/GuatNet/releases/download/v1/x-setup.exe",
		"https://objects.githubusercontent.com/github-production-release-asset/x",
		"https://release-assets.githubusercontent.com/x",
		"https://gh-proxy.com/https://github.com/wmej/GuatNet/releases/download/v1/x-setup.exe",
		"https://gh-proxy.org/https://api.github.com/repos/wmej/GuatNet/releases/latest",
	} {
		if !isAllowedDownloadURL(ok) {
			t.Errorf("应允许 %q", ok)
		}
	}
	for _, bad := range []string{
		"http://github.com/wmej/GuatNet/releases/download/v1/x-setup.exe",
		"https://github.com.evil.example/x-setup.exe",
		"https://evil.example/https://github.com/x-setup.exe",
		"https://github.com@evil.example/x-setup.exe",
		"https://github.com:444/x-setup.exe",
		"https://objects.githubusercontent.com.evil.example/x",
		"https://gh-proxy.com.evil.example/https://github.com/x-setup.exe",
		"not a url",
	} {
		if isAllowedDownloadURL(bad) {
			t.Errorf("应拒绝 %q", bad)
		}
	}
}

func TestBuildDownloadCandidatesUsesProxyFirst(t *testing.T) {
	old := append([]string(nil), ghProxyBases...)
	ghProxyBases = []string{"https://gh-proxy.com", "https://gh-proxy.org/"}
	defer func() { ghProxyBases = old }()

	assetURL := "https://github.com/wmej/GuatNet/releases/download/v1.0.13/GuatNet-v1.0.13-win-x64-setup.exe"
	got := buildDownloadCandidates(assetURL)
	want := []string{
		"https://gh-proxy.com/" + assetURL,
		"https://gh-proxy.org/" + assetURL,
		assetURL,
	}
	if len(got) != len(want) {
		t.Fatalf("候选数量 = %d, want %d：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("候选[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if got := buildDownloadCandidates("https://evil.example/setup.exe"); len(got) != 0 {
		t.Fatalf("非 GitHub 地址不应生成候选：%v", got)
	}
}

func TestFetchUpdateReleasePrefersProxy(t *testing.T) {
	var proxyHits, githubHits int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&proxyHits, 1)
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9","assets":[]}`))
	}))
	defer proxy.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&githubHits, 1)
		_, _ = w.Write([]byte(`{"tag_name":"v8.8.8","assets":[]}`))
	}))
	defer github.Close()

	oldAPI := latestReleaseAPI
	oldBases := append([]string(nil), ghProxyBases...)
	latestReleaseAPI = github.URL
	ghProxyBases = []string{proxy.URL}
	defer func() { latestReleaseAPI = oldAPI; ghProxyBases = oldBases }()

	rel, channel, err := fetchUpdateRelease()
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v9.9.9" {
		t.Fatalf("应使用代理返回的版本，实际：%q", rel.TagName)
	}
	if channel == updateChannelGitHub {
		t.Fatalf("命中的应是代理通道，实际：%q", channel)
	}
	if got := atomic.LoadInt32(&proxyHits); got != 1 {
		t.Fatalf("代理请求次数 = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&githubHits); got != 0 {
		t.Fatalf("代理成功时不应再请求 GitHub 直连，实际 %d 次", got)
	}
}

func TestFetchUpdateReleaseFallsBackToGitHub(t *testing.T) {
	var proxyHits, githubHits int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&proxyHits, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&githubHits, 1)
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9","assets":[]}`))
	}))
	defer github.Close()

	oldAPI := latestReleaseAPI
	oldBases := append([]string(nil), ghProxyBases...)
	latestReleaseAPI = github.URL
	ghProxyBases = []string{proxy.URL}
	defer func() { latestReleaseAPI = oldAPI; ghProxyBases = oldBases }()

	rel, channel, err := fetchUpdateRelease()
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v9.9.9" || channel != updateChannelGitHub {
		t.Fatalf("应回退到 GitHub 直连，得到 tag=%q channel=%q", rel.TagName, channel)
	}
	if got := atomic.LoadInt32(&proxyHits); got != 1 {
		t.Fatalf("代理请求次数 = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&githubHits); got != 1 {
		t.Fatalf("GitHub 直连请求次数 = %d, want 1", got)
	}
}

func TestDownloadToTempFallsBackToSecondURL(t *testing.T) {
	payload := make([]byte, 1<<20+1)
	for i := range payload {
		payload[i] = byte(i)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer good.Close()

	name := "GuatNet-test-fallback-setup.exe"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	path, err := downloadToTemp([]string{
		bad.URL + "/" + name,
		good.URL + "/" + name,
	}, digest, newAppState())
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != int64(len(payload)) {
		t.Fatalf("大小 = %d, want %d", fi.Size(), len(payload))
	}
}

func TestDownloadRedirectAllowlist(t *testing.T) {
	via := []*http.Request{{}}
	bad, _ := http.NewRequest(http.MethodGet, "https://evil.example/setup.exe", nil)
	if err := downloadHTTP.CheckRedirect(bad, via); err == nil {
		t.Fatal("应拒绝重定向到非白名单地址")
	}
	good, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/x", nil)
	if err := downloadHTTP.CheckRedirect(good, via); err != nil {
		t.Fatalf("应允许 GitHub 资产域名重定向：%v", err)
	}
}

func TestMaskSecrets(t *testing.T) {
	in := "http://user:secret@proxy:8080/path?DDDDD=202400000000&upass=abc123&0MKKey=123456"
	out := maskSecrets(in)

	for _, bad := range []string{"secret", "202400000000", "abc123"} {
		if strings.Contains(out, bad) {
			t.Fatalf("maskSecrets 泄漏了 %q：%s", bad, out)
		}
	}
}

func TestRedact(t *testing.T) {
	c := &DrcomClient{cfg: Config{Account: "202400000000", Password: "p@ss&word"}}
	// 模拟 *url.Error：完整请求 URL 里带明文和 URL 编码后的密码
	in := `Get "http://10.1.2.3/drcom/login?DDDDD=202400000000&upass=p%40ss%26word&0MKKey=123456": dial tcp 10.1.2.3:80: connection refused`
	out := c.redact(in)

	for _, bad := range []string{"p@ss&word", "p%40ss%26word", "202400000000"} {
		if strings.Contains(out, bad) {
			t.Fatalf("redact 泄漏了 %q：%s", bad, out)
		}
	}
}
