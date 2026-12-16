package main

import (
	"sync"
	"time"
)

type Status string

const (
	StatusOffline Status = "offline"
	StatusAuthing Status = "authing"
	StatusOnline  Status = "online"
)

const (
	maxLogLines = 200

	// 开机自启状态要查注册表，界面每秒拉一次快照，缓存几秒足够。
	autoStartTTL = 5 * time.Second
)

// AppState 是守护线程和界面线程之间唯一共享的状态。
// 所有字段都在锁内读写；界面只拿快照。
type AppState struct {
	mu          sync.Mutex
	status      Status
	onlineSince time.Time
	reconnects  int
	lastError   string
	// sessionOther 非空表示"网络是通的，但会话属于别的账号"（已打码）。
	// 和 lastError 分开存：在线时 setStatus 会清 lastError。
	sessionOther string
	logs         []string

	autoStart   bool
	autoStartAt time.Time

	updating     bool
	updStatus    updateStatus
	updLatest    string
	updChannel   string   // 成功检查更新时的线路：github / gh-proxy.com / gh-proxy.org
	updURLs      []string // 安装包下载候选地址，按优先顺序
	updDigest    string   // 安装包摘要，形如 sha256:<hex>
	updErr       string
	updAuto      bool   // 本次结果是否来自启动自动检查（决定要不要弹窗）
	updProgress  int    // 下载进度 0–100，0 表示未知
	updFailStage string // "check" 或 "download"，决定失败文案
}

// updateStatus 是检查更新的界面状态。
type updateStatus string

const (
	updIdle        updateStatus = ""
	updChecking    updateStatus = "checking"
	updLatest      updateStatus = "latest"
	updAvailable   updateStatus = "available"
	updDownloading updateStatus = "downloading"
	updFailed      updateStatus = "failed"
)

func newAppState() *AppState {
	return &AppState{status: StatusOffline, logs: make([]string, 0, maxLogLines)}
}

func (s *AppState) setStatus(st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if st == StatusOnline && s.status != StatusOnline {
		s.onlineSince = time.Now()
	}
	if st != StatusOnline {
		s.onlineSince = time.Time{}
	}
	s.status = st
}

func (s *AppState) setError(msg string) {
	s.mu.Lock()
	s.lastError = msg
	s.mu.Unlock()
}

// setSessionOther 记录"当前会话属于别的账号"，空串表示会话正常或没有会话。
func (s *AppState) setSessionOther(masked string) {
	s.mu.Lock()
	s.sessionOther = masked
	s.mu.Unlock()
}

func (s *AppState) addReconnect() {
	s.mu.Lock()
	s.reconnects++
	s.mu.Unlock()
}

// autoStartCached 最多每 autoStartTTL 查一次注册表，避免界面轮询把它变成 1 Hz 查询。
func (s *AppState) autoStartCached() bool {
	s.mu.Lock()
	if !s.autoStartAt.IsZero() && time.Since(s.autoStartAt) < autoStartTTL {
		v := s.autoStart
		s.mu.Unlock()
		return v
	}
	s.mu.Unlock()

	v := autoStartEnabled() // 注册表调用放在锁外

	s.mu.Lock()
	s.autoStart = v
	s.autoStartAt = time.Now()
	s.mu.Unlock()
	return v
}

// setAutoStartCache 在界面刚改过开机自启后立刻同步，别让界面看到旧值。
func (s *AppState) setAutoStartCache(on bool) {
	s.mu.Lock()
	s.autoStart = on
	s.autoStartAt = time.Now()
	s.mu.Unlock()
}

// beginUpdateCheck 进入检查中；已有检查在跑时返回 false，避免并发请求。
func (s *AppState) beginUpdateCheck() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updating || s.updStatus == updDownloading {
		return false
	}
	s.updating = true
	s.updStatus = updChecking
	s.updErr = ""
	s.updChannel = ""
	return true
}

// finishUpdateCheck 写入检查结果。
// 注意：调用方不要在持锁时写日志（logger 会再拿这把锁）。
func (s *AppState) finishUpdateCheck(latest, channel string, urls []string, digest string, hasNewer bool, failMsg string, manual bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updating = false
	s.updAuto = !manual

	switch {
	case failMsg != "":
		s.updURLs = nil
		s.updDigest = ""
		s.updChannel = ""
		// 启动检查失败保持静默，手动检查才把原因展示出来
		if manual {
			s.updStatus = updFailed
			s.updErr = failMsg
			s.updFailStage = "check"
		} else {
			s.updStatus = updIdle
			s.updErr = ""
		}
	case hasNewer:
		s.updStatus = updAvailable
		s.updLatest = latest
		s.updChannel = channel
		s.updURLs = append([]string(nil), urls...)
		s.updDigest = digest
		s.updErr = ""
		s.updProgress = 0
	default:
		s.updStatus = updLatest
		s.updLatest = latest
		s.updChannel = channel
		s.updURLs = nil
		s.updDigest = ""
		s.updErr = ""
		s.updProgress = 0
	}
}

// beginUpdateDownload 进入下载状态；已有下载在跑时返回 false。
func (s *AppState) beginUpdateDownload() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updStatus == updDownloading {
		return false
	}
	s.updStatus = updDownloading
	s.updProgress = 0
	s.updErr = ""
	return true
}

func (s *AppState) setUpdateProgress(p int) {
	s.mu.Lock()
	s.updProgress = p
	s.mu.Unlock()
}

// finishUpdateDownload 记录下载失败；成功时进程会很快退出，不需要改状态。
func (s *AppState) finishUpdateDownload(failMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if failMsg == "" {
		s.updProgress = 100
		return
	}
	s.updStatus = updFailed
	s.updErr = failMsg
	s.updFailStage = "download"
	s.updProgress = 0
}

// updateDownloadTarget 返回检查结果里的安装包下载候选（按优先顺序）和期望的 SHA-256 摘要。
func (s *AppState) updateDownloadTarget() ([]string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.updURLs...), s.updDigest
}

func (s *AppState) addLog(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.logs) >= maxLogLines {
		copy(s.logs, s.logs[len(s.logs)-maxLogLines+1:])
		s.logs = s.logs[:maxLogLines-1]
	}
	s.logs = append(s.logs, line)
}

// uiState 是发给前端的结构，字段名和 index.html 里的保持一致。
type uiState struct {
	Status          string   `json:"status"`
	Account         string   `json:"account"`
	Gateway         string   `json:"gateway"`
	ISP             int      `json:"isp"`
	UptimeSec       int64    `json:"uptimeSec"`
	Reconnects      int      `json:"reconnects"`
	LastError       string   `json:"lastError"`
	SessionOther    string   `json:"sessionOther"`
	Logs            []string `json:"logs"`
	AutoStart       bool     `json:"autoStart"`
	FirstRun        bool     `json:"firstRun"`
	UpdateStatus    string   `json:"updateStatus"`
	UpdateVersion   string   `json:"updateVersion"`
	UpdateURL       string   `json:"updateUrl"`
	UpdateChannel   string   `json:"updateChannel"`
	UpdateError     string   `json:"updateError"`
	UpdateAuto      bool     `json:"updateAuto"`
	UpdateProgress  int      `json:"updateProgress"`
	UpdateFailStage string   `json:"updateFailStage"`
}

func (s *AppState) snapshot(cfg Config) uiState {
	auto := s.autoStartCached()

	s.mu.Lock()
	defer s.mu.Unlock()

	var up int64
	if s.status == StatusOnline && !s.onlineSince.IsZero() {
		up = int64(time.Since(s.onlineSince).Seconds())
	}

	logs := make([]string, len(s.logs))
	copy(logs, s.logs)

	var firstURL string
	if len(s.updURLs) > 0 {
		firstURL = s.updURLs[0]
	}

	return uiState{
		Status:          string(s.status),
		Account:         cfg.Account,
		Gateway:         cfg.Gateway,
		ISP:             cfg.ISP,
		UptimeSec:       up,
		Reconnects:      s.reconnects,
		LastError:       s.lastError,
		SessionOther:    s.sessionOther,
		Logs:            logs,
		AutoStart:       auto,
		FirstRun:        !cfg.FirstRunDone,
		UpdateStatus:    string(s.updStatus),
		UpdateVersion:   s.updLatest,
		UpdateURL:       firstURL,
		UpdateChannel:   s.updChannel,
		UpdateError:     s.updErr,
		UpdateAuto:      s.updAuto,
		UpdateProgress:  s.updProgress,
		UpdateFailStage: s.updFailStage,
	}
}
