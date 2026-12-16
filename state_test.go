package main

import (
	"strings"
	"testing"
)

// 在线状态下也可能有需要给用户看的错误（例如"认证冷却中"），
// setStatus 不应该把它清掉；清理由真正成功的路径显式调用 setError("")。
func TestSetStatusOnlineKeepsLastError(t *testing.T) {
	st := newAppState()
	st.setError("认证冷却中，请稍候")
	st.setStatus(StatusOnline)
	if got := stateLastError(st); got != "认证冷却中，请稍候" {
		t.Fatalf("切到在线后 lastError = %q", got)
	}
}

func TestFinishUpdateCheckStoresChannelAndCandidates(t *testing.T) {
	st := newAppState()
	digest := "sha256:" + strings.Repeat("a", 64)
	urls := []string{"https://gh-proxy.com/https://github.com/x-setup.exe", "https://github.com/x-setup.exe"}

	st.finishUpdateCheck("1.0.13", "gh-proxy.com", urls, digest, true, "", false)
	gotURLs, gotDigest := st.updateDownloadTarget()
	if len(gotURLs) != 2 || gotURLs[0] != urls[0] || gotURLs[1] != urls[1] || gotDigest != digest {
		t.Fatalf("下载目标 = %v %q", gotURLs, gotDigest)
	}
	snap := st.snapshot(defaultConfig())
	if snap.UpdateChannel != "gh-proxy.com" || snap.UpdateURL != urls[0] || snap.UpdateStatus != string(updAvailable) {
		t.Fatalf("状态快照 = channel %q url %q status %q", snap.UpdateChannel, snap.UpdateURL, snap.UpdateStatus)
	}

	st.finishUpdateCheck("", "", nil, "", false, "所有更新源都失败", true)
	gotURLs, gotDigest = st.updateDownloadTarget()
	if len(gotURLs) != 0 || gotDigest != "" {
		t.Fatalf("失败后仍保留下载目标：%v %q", gotURLs, gotDigest)
	}
	if snap := st.snapshot(defaultConfig()); snap.UpdateChannel != "" || snap.UpdateStatus != string(updFailed) {
		t.Fatalf("失败后状态快照 = channel %q status %q", snap.UpdateChannel, snap.UpdateStatus)
	}
}
