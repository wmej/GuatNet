package main

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/energye/systray"
)

const (
	// maxLoginFails 是"连续临时失败"的提示阈值。达到后仍会按冷却间隔继续探测重试。
	maxLoginFails = 6

	// 两次【提交认证请求】之间的最小间隔。校园门户对短时间内的重复登录会
	// "强制注销"并冷却，所以每次 HTTP 提交都要按这个间隔来，而不是只在
	// 一轮重试开始前检查一次。
	minLoginGap = 45 * time.Second

	// 认证成功后等门户生效：实测需要十几秒，期间探测不到不代表失败
	verifyTries = 4
	verifyGap   = 4 * time.Second

	// 刚提交过认证时，给门户留出刷新会话的时间。
	// 这段窗口内即使探测到旧账号，也不判定为"账号不一致"，免得刚登录就误弹窗。
	mismatchGrace = 30 * time.Second
)

// App 把配置、状态、守护循环串在一起。
type App struct {
	cfgMu sync.RWMutex
	cfg   Config

	st    *AppState
	force chan struct{}
	log   *logger

	lastLogin time.Time // 上次真正提交认证请求的时间，用于冷却判断

	// 以下字段只在 daemon goroutine 里读写，不需要加锁。
	loginRejected  bool                     // 门户明确拒绝过（账号/密码不对等）：暂停自动重试
	loginRejectCfg Config                   // 被拒时的配置；配置改了就不再受旧拒绝限制
	loginRejectErr string                   // 给用户看的拒绝原因（已脱敏）
	loginFails     int                      // 连续的网络/协议临时失败次数，用于日志
	now            func() time.Time         // 测试可注入时钟；nil 用 time.Now
	waitFn         func(time.Duration) bool // 测试可注入的复探等待；nil 用 waitVerify
	configPathFn   func() string            // 测试可注入配置路径；nil 用 configFilePath
	writeConfigFn  func(string, Config) error
	autoStartFn    func(bool) error
}

func (a *App) Config() Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg
}

func (a *App) setConfig(c Config) {
	a.cfgMu.Lock()
	a.cfg = c
	a.cfgMu.Unlock()
}

func (a *App) nowTime() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *App) dataConfigPath() string {
	if a.configPathFn != nil {
		return a.configPathFn()
	}
	return configFilePath()
}

func (a *App) writeConfig(c Config) error {
	if a.writeConfigFn != nil {
		return a.writeConfigFn(a.dataConfigPath(), c)
	}
	return saveConfig(a.dataConfigPath(), c)
}

func (a *App) applyAutoStart(on bool) error {
	if a.autoStartFn != nil {
		return a.autoStartFn(on)
	}
	return setAutoStart(on)
}

// Force 请求立刻做一次认证（界面按钮、托盘菜单都会调）。
func (a *App) Force() {
	select {
	case a.force <- struct{}{}:
	default:
	}
}

func main() {
	// 必须最先调用：否则高分屏上整个界面会被系统拉伸，字发虚
	enableDPIAwareness()

	// 双开会让两个守护线程互相顶掉会话，先挡掉
	if !ensureSingleInstance() {
		return
	}

	cfgPath := configFilePath()
	cfg, err := loadConfig(cfgPath)
	brokenBackup := ""
	if err != nil {
		// 解析失败时先留一份底，否则下次保存会把用户的账号彻底覆盖
		if p, berr := backupConfigFile(cfgPath); berr == nil {
			brokenBackup = p
		}
		cfg = defaultConfig()
	}

	st := newAppState()
	a := &App{cfg: cfg, st: st, force: make(chan struct{}, 1)}

	logPath := logFilePath(cfg.LogFile)
	log, err := newLogger(logPath, st)
	if err != nil {
		messageBox("GuatNet", "无法写入日志文件：\n"+logPath)
		return
	}
	a.log = log
	defer log.Close()

	if brokenBackup != "" {
		a.log.Warn("配置文件无法读取（格式错误或密码解密失败），已备份为 %s，本次使用默认配置", brokenBackup)
	}
	a.log.Info("GuatNet 启动｜网关 %s｜ISP %d", cfg.Gateway, cfg.ISP)
	if cfg.Account == "" {
		a.log.Warn("还没有配置账号，请在「设置」里填写")
	}

	// 旧版把密码明文写在 config.json。新版本首次启动时立刻迁移成 DPAPI 密文，
	// 失败也不影响内存里的密码（下次保存会再试）。
	if cfg.legacyPassword {
		if err := a.writeConfig(cfg); err != nil {
			a.log.Warn("明文密码迁移为 DPAPI 加密失败（下次保存会重试）：%s", err)
		} else {
			cfg.legacyPassword = false
			a.setConfig(cfg)
			a.log.Info("已将明文密码迁移为当前 Windows 用户加密存储")
		}
	}

	// 守护循环和界面各占一个线程，托盘跑在主线程
	go a.daemon()
	go runUI(a)
	go a.scheduleStartupUpdateCheck()

	systray.Run(a.onTrayReady, func() {})
}

// ---------------- 守护循环 ----------------

func (a *App) daemon() {
	fails := 0
	wasOnline := false
	wasMismatch := false

	for {
		cfg := a.Config()

		if cfg.Account == "" || cfg.Password == "" {
			a.st.setStatus(StatusOffline)
			a.st.setSessionOther("")
			a.st.setError("未设置账号或密码")
			select {
			case <-a.force:
			case <-time.After(time.Duration(cfg.ProbeEverySec) * time.Second):
			}
			continue
		}

		client := newDrcomClient(cfg)
		probe := newProber(cfg)

		pr := probe.check()
		switch pr.state {
		case campusLoggedIn:
			// 已经在线（不管是本机账号还是别的账号）：之前"被拒后暂停自动重试"的
			// 状态可以解除了，等下次掉线再正常尝试。
			a.loginRejected = false
			a.loginFails = 0
			// 门户说在线，但会话不一定是本机配置的账号认证的：
			// 别人登录过、或旧会话还没过期，都会走到这里。
			// 只提示不自动顶号，由用户在确认弹窗里决定。
			other := ""
			if time.Since(a.lastLogin) > mismatchGrace {
				other = sessionMismatch(pr.uid, cfg.Account)
			}
			a.st.setSessionOther(other)
			if other != "" && !wasMismatch {
				a.log.Warn("当前在线账号 %s 与本机保存的账号不一致，未自动重新认证", other)
			}
			wasMismatch = other != ""

			if !wasOnline {
				a.log.Info("已恢复联网")
			}
			wasOnline = true
			fails = 0
			a.st.setStatus(StatusOnline)
			a.st.setError("")

		case campusLoggedOut:
			// 明确知道"在校园网但没认证"，直接认证，不用等阈值
			if !wasOnline {
				a.log.Warn("检测到校园网未认证")
			}
			wasOnline = false
			wasMismatch = false
			fails = 0
			a.st.setSessionOther("")
			a.st.setStatus(StatusOffline)
			a.st.setError(pr.detail)
			a.tryLogin(client, probe, cfg)
			wasOnline = probe.online()
			if wasOnline {
				a.st.setStatus(StatusOnline)
				a.st.setError("")
			} else {
				a.st.setStatus(StatusOffline)
			}

		default: // campusUnreachable
			fails++
			// 只在刚掉线时记一条：一直连不上就不再每 20 秒刷屏
			if wasOnline || fails == 1 {
				a.log.Info("%s", pr.detail)
			}
			wasOnline = false
			wasMismatch = false
			a.st.setSessionOther("")
			a.st.setStatus(StatusOffline)
			a.st.setError(pr.detail)
		}

		select {
		case <-a.force:
			// 配置可能刚在设置里保存过，重建客户端，
			// 否则会拿旧账号/旧网关去认证
			cfg = a.Config()
			client = newDrcomClient(cfg)
			probe = newProber(cfg)

			// 这是用户主动发起的重连/保存配置：上一次被门户拒绝后的暂停状态解除一次。
			a.loginRejected = false

			if cfg.Account == "" || cfg.Password == "" {
				wasOnline = false
				wasMismatch = false
				a.st.setSessionOther("")
				a.st.setStatus(StatusOffline)
				a.st.setError("未设置账号或密码")
				continue
			}

			cur := probe.check()
			wait := a.cooldownRemaining()
			switch {
			case cur.state == campusUnreachable:
				a.log.Warn("%s，跳过认证", cur.detail)
				wasOnline = false
				wasMismatch = false
				a.st.setSessionOther("")
				a.st.setStatus(StatusOffline)
				a.st.setError(cur.detail)

			case wait > 0:
				// 用户点了重连，但冷却中：如实说明还要等多久，别假装认证过
				a.log.Warn("刚提交过认证，%d 秒内不重复提交（门户会强制注销并冷却）",
					int(wait/time.Second)+1)
				a.st.setError("认证冷却中，请稍候")
				if cur.state == campusLoggedIn {
					// 之前可能是被中断的"正在认证…"，以这次探测为准恢复在线显示；
					// lastError 会由界面在在线状态下继续显示，直到下一次探测清掉。
					wasOnline = true
					a.st.setStatus(StatusOnline)
				} else {
					// 门户已不在线时别继续显示旧的"已连接"
					wasOnline = false
					wasMismatch = false
					a.st.setSessionOther("")
					a.st.setStatus(StatusOffline)
				}

			default:
				if cur.state == campusLoggedIn {
					// 用户主动点了重连，就真的重来一次（会替换掉现有会话）
					a.log.Info("按要求重新认证（当前已在线，旧会话会被替换）")
				}
				attempted := a.tryLogin(client, probe, cfg)
				if attempted {
					// 已经用本机账号重新提交，先把"账号不一致"提示撤掉；
					// 门户若仍未切换，下一轮探测会重新发现（宽限期内不会重复弹窗）
					a.st.setSessionOther("")
					wasMismatch = false
				}
				wasOnline = probe.online()
				if wasOnline {
					a.st.setStatus(StatusOnline)
				} else {
					a.st.setStatus(StatusOffline)
				}
			}
		case <-time.After(time.Duration(cfg.ProbeEverySec) * time.Second):
		}
	}
}

// operatorName 把 R3 编号翻成给人看的名字。
func operatorName(isp int) string {
	names := []string{"校园网", "中国电信", "中国联通", "中国移动", "中国广电"}
	if isp >= 0 && isp < len(names) {
		return names[isp]
	}
	return "校园网"
}

// cooldownRemaining 返回距离允许下次提交还要等多久，0 表示可以提交。
func (a *App) cooldownRemaining() time.Duration {
	if a.lastLogin.IsZero() {
		return 0
	}
	if wait := minLoginGap - a.nowTime().Sub(a.lastLogin); wait > 0 {
		return wait
	}
	return 0
}

// tryLogin 在冷却期外才真正提交一次认证，避免把门户惹毛。
// 返回是否真的提交了认证；冷却中、未配置账号密码、或处于"被拒暂停"时返回 false。
//
// 一次只提交一个 HTTP 请求：重试由 daemon 下一轮探测重新进入这里完成，
// 这样每次提交之间都会经过 cooldownRemaining 的检查，不会因为函数内部的
// 退避循环而绕过 45 秒冷却。
func (a *App) tryLogin(client *DrcomClient, probe *prober, cfg Config) bool {
	if cfg.Account == "" || cfg.Password == "" {
		a.st.setError("未设置账号或密码")
		return false
	}

	if a.loginRejected {
		if a.loginRejectCfg == cfg {
			// 门户明确拒绝过（通常是账号或密码不对）：不自动重试，
			// 等用户修改配置或主动点重连。
			a.st.setError(a.loginRejectErr)
			return false
		}
		// 配置已经变了，旧的拒绝不该拦住新的凭据
		a.loginRejected = false
	}

	if wait := a.cooldownRemaining(); wait > 0 {
		// 只在冷却刚开始时记一条，避免每轮探测都刷日志
		if wait > minLoginGap-5*time.Second {
			a.log.Warn("刚提交过认证，%d 秒内不重复提交（门户会强制注销并冷却）",
				int(wait/time.Second)+1)
		}
		a.st.setError("认证冷却中，请稍候")
		return false
	}
	a.lastLogin = a.nowTime()
	a.loginOnce(client, probe, cfg)
	return true
}

// loginOnce 提交一次认证，门户返回成功后复探确认。
func (a *App) loginOnce(client *DrcomClient, probe *prober, cfg Config) {
	a.st.setStatus(StatusAuthing)
	a.log.Info("开始认证（%s）：%s", operatorName(cfg.ISP), client.maskedURL())

	res, err := client.Login()
	switch {
	case err != nil:
		// err 是 *url.Error，文本里含完整请求 URL，必须先脱敏
		a.loginFails++
		a.log.Error("认证请求失败（连续第 %d 次）：%s", a.loginFails, client.redact(err.Error()))
		a.st.setError("认证请求失败")
		if a.loginFails%maxLoginFails == 0 {
			a.log.Warn("已连续 %d 次认证请求失败，之后仍按冷却间隔探测重试", maxLoginFails)
		}

	case res.OK:
		a.loginFails = 0
		a.log.Info("认证成功（result=%s）", res.Code)
		a.st.addReconnect()
		a.st.setError("")

		// 门户返回成功后，会话生效需要一段时间，多探几轮再下结论。
		// 必须同时确认门户会话属于本机配置的账号：门户上若还挂着别人的旧会话，
		// 只判断"存在会话"会把旧会话误当成这次认证已经生效。
		for k := 1; k <= verifyTries; k++ {
			if a.waitVerify(verifyGap) {
				return // 用户又点了重连/保存：信号已放回队列，留给主循环处理
			}
			if pr := probe.check(); pr.belongsToAccount(cfg.Account) {
				a.log.Info("复探通过，本机账号已在线（等待 %d 秒）", k*int(verifyGap/time.Second))
				a.st.setError("")
				return
			}
		}
		a.log.Warn("门户已接受，但 %ds 内未确认本机账号在线，稍后再探", verifyTries*int(verifyGap/time.Second))
		a.st.setError("门户已接受，等待生效")

	default:
		if res.Code == "" {
			// 没解析到 result，可能是门户异常页/劫持页：按临时故障处理，冷却后再试
			a.loginFails++
			a.log.Warn("认证响应无法识别：%s", client.redact(res.Msg))
			a.st.setError("认证响应异常")
			return
		}
		// 门户给了明确的业务拒绝（result 不是 1）：通常是账号或密码不对。
		// 自动重试只会让门户冷却甚至锁号，停下来等用户改配置或主动重连。
		a.loginFails = 0
		a.loginRejected = true
		a.loginRejectCfg = cfg
		a.loginRejectErr = "认证被拒：" + client.redact(res.Msg)
		a.log.Warn("认证被拒（result=%s）：%s", res.Code, client.redact(res.Msg))
		a.st.setError(a.loginRejectErr)
	}
}

// waitVerify 等待下一次复探；若期间收到 Force，则把信号放回队列并提前返回 true。
// 这样点击"立即重连"或保存新配置时不用等完整个复探等待。
func (a *App) waitVerify(d time.Duration) bool {
	if a.waitFn != nil {
		return a.waitFn(d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return false
	case <-a.force:
		a.Force() // 不吞掉用户这次请求，交还主循环处理
		return true
	}
}

// ---------------- 界面回调 ----------------

// saveFromUI 接收界面传来的 JSON，校验后写盘并热更新。
func (a *App) saveFromUI(payload string) string {
	var in struct {
		Account   string  `json:"account"`
		Password  *string `json:"password"`
		ISP       int     `json:"isp"`
		Gateway   string  `json:"gateway"`
		AutoStart *bool   `json:"autoStart"`
	}
	if err := json.Unmarshal([]byte(payload), &in); err != nil {
		return "参数格式错误"
	}
	// 账号允许为空：先配好开机自启、网关这些也算有效保存，
	// 不然没填账号时连开关都拨不动。
	cfg := a.Config()
	cfg.Account = in.Account
	cfg.ISP = in.ISP
	if in.Gateway != "" {
		cfg.Gateway = in.Gateway
	}
	// 界面会回填已保存密码：空串是用户主动清空，字段缺失才表示保持原值
	if in.Password != nil {
		cfg.Password = *in.Password
	}
	cfg = normalize(cfg)

	// 先做注册表操作：开机自启失败时不要先把新配置落盘，
	// 否则会出现"磁盘已改、内存/注册表没改"的半保存状态。
	if in.AutoStart != nil {
		if err := a.applyAutoStart(*in.AutoStart); err != nil {
			return "设置开机自启失败：" + err.Error()
		}
		a.st.setAutoStartCache(*in.AutoStart)
	}
	if err := a.writeConfig(cfg); err != nil {
		return "写入配置失败：" + err.Error()
	}
	cfg.legacyPassword = false

	a.setConfig(cfg)
	a.log.Info("配置已更新｜网关 %s｜ISP %d", cfg.Gateway, cfg.ISP)

	// 配置变了，立刻重新认证一次
	a.Force()
	return ""
}

// applyFirstRun 标记"使用须知已读"，下次启动不再弹。
// 开机自启改由安装包勾选，或用户在通用设置里手动开。
func (a *App) applyFirstRun() string {
	cfg := a.Config()
	cfg.FirstRunDone = true

	if err := a.writeConfig(cfg); err != nil {
		return err.Error()
	}
	cfg.legacyPassword = false
	a.setConfig(cfg)
	a.log.Info("已确认使用须知")
	return ""
}

// ---------------- 托盘 ----------------

// quitApp 先拆掉 WebView2、落盘日志，再退出进程。
// os.Exit 不会执行 main 里的 defer，所以这里手动收尾。
func (a *App) quitApp() {
	shutdownUI(2 * time.Second)
	if a.log != nil {
		_ = a.log.Close()
	}
	os.Exit(0)
}

func (a *App) onTrayReady() {
	systray.SetIcon(trayIcon)
	systray.SetTitle("GuatNet")
	systray.SetTooltip("GuatNet · 校园网自动认证")

	mOpen := systray.AddMenuItem("打开面板", "显示主窗口")
	mReconnect := systray.AddMenuItem("立即重连", "马上重新认证一次")
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("退出", "退出 guatnet")

	systray.SetOnClick(func(systray.IMenu) { showMainWindow() })
	systray.SetOnDClick(func(systray.IMenu) { showMainWindow() })

	mOpen.Click(func() { showMainWindow() })
	mReconnect.Click(func() { a.Force() })
	mQuit.Click(func() {
		systray.Quit()
		a.quitApp()
	})
}
