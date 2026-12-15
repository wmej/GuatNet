package main

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// campusState 是"和校园网的关系"，比"能不能上网"更准确。
//
// 之前用 generate_204 判断，连手机热点也会返回 204 → 误判成"已连接"。
// 现在直接问认证门户：它认识你（有会话）才算已认证。
type campusState int

const (
	campusUnreachable campusState = iota // 门户都连不上 → 不在校园网
	campusLoggedOut                      // 门户在，但没登录
	campusLoggedIn                       // 门户在，且已有会话
)

type probeResult struct {
	state campusState
	ip    string // 门户看到的本机 IP
	uid   string // 门户会话账号，只用于和配置比对，不直接进日志或界面
	// detail 是给人看的原因，不能带 uid（学号）
	detail string
}

type prober struct {
	gw   string
	http *http.Client
}

func newProber(cfg Config) *prober {
	return &prober{
		gw: cfg.Gateway,
		http: &http.Client{
			Timeout: time.Duration(cfg.ProbeTimeoutSec) * time.Second,
		},
	}
}

var (
	reUID   = regexp.MustCompile(`uid\s*=\s*'([^']*)'`)
	reV4    = regexp.MustCompile(`v4ip\s*=\s*'([0-9]{1,3}(?:\.[0-9]{1,3}){3})'`)
	reTitle = regexp.MustCompile(`<title>([^<]*)</title>`)
)

// check 问一次门户：我现在是什么状态。
func (p *prober) check() probeResult {
	// 加个时间戳，避免被缓存成旧页面
	url := fmt.Sprintf("http://%s/?_=%d", p.gw, time.Now().UnixNano())
	resp, err := p.http.Get(url)
	if err != nil {
		return probeResult{
			state:  campusUnreachable,
			detail: "连不上认证门户 " + p.gw + "，可能不在校园网",
		}
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	page := string(body) // 页面是 GBK，但下面要匹配的都是 ASCII 片段

	uid, ip := parsePortalPage(page)
	r := probeResult{state: campusLoggedOut, uid: uid, ip: ip}

	// 门户用 uid 表示当前会话：有值说明已登录
	switch {
	case uid != "":
		r.state = campusLoggedIn
		r.detail = "已认证" // uid（学号）交给调用方比对，不进日志
	case isLogoutPage(page):
		// 有些版本不返回 uid，但页面是注销页，说明也是在线
		r.state = campusLoggedIn
		r.detail = "已认证"
	default:
		r.state = campusLoggedOut
		r.detail = "在校园网，但还没有认证"
	}
	return r
}

// parsePortalPage 从门户首页里提取会话账号（uid）和本机 IP。
// 抽成纯函数是为了能直接拿页面片段做单测，不必起 HTTP。
func parsePortalPage(page string) (uid, ip string) {
	if m := reV4.FindStringSubmatch(page); len(m) == 2 {
		ip = m[1]
	}
	if m := reUID.FindStringSubmatch(page); len(m) == 2 {
		uid = strings.TrimSpace(m[1])
	}
	return uid, ip
}

func isLogoutPage(page string) bool {
	if m := reTitle.FindStringSubmatch(page); len(m) == 2 {
		return m[1] == "注销页" || m[1] == "在线状态页"
	}
	return false
}

// online 保留给旧调用方：只有"已认证"才算在线。
func (p *prober) online() bool {
	return p.check().state == campusLoggedIn
}

// belongsToAccount 判断这次探测到的会话是否能确认属于 account。
// 门户返回了 uid 就必须一致；页面没有 uid、只能靠注销页标题判定在线时
// 无法核对账号，沿用旧逻辑视为在线。
func (pr probeResult) belongsToAccount(account string) bool {
	if pr.state != campusLoggedIn {
		return false
	}
	return pr.uid == "" || sameAccount(pr.uid, account)
}
