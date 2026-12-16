# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

# GuatNet 项目规则

## 打包与发布

- **推送必须同时发布 Release**，一次动作整套走完：推 `main` → 打 `v<版本>` tag 并推送 → 创建 GitHub Release → 上传资产
- 发布资产固定两个：`GuatNet-v<版本>-win-x64-setup.exe` 和 `GuatNet-v<版本>-win-x64-portable.exe`（绿色版就是 `guatnet.exe` 改名）
- Release 说明沿用 v1.0.3 的六段式模板：程序简介 → `## 下载哪一个？`（安装版/绿色版对照表）→ `## 本次更新（vX）` → `## 功能` → `## 环境要求` → 非官方声明；只改版本号与更新内容
- 不要自行决定推送；用户要求推送时再执行，但发布必须跟着推送一起做完
- 改代码时只做编译验证：`go build -o /tmp/check.exe .`

## 版本号

- 每次改动都要升 patch 版本号（1.0.3 → 1.0.4 → …）
- 版本源是 `version.go` 的 `appVersion`，同步 `installer/guatnet.iss` 的 `#define MyAppVersion`
- `ui/index.html` 用 `{{VERSION}}` 占位符，由 `SetHtml` 注入，不要再手写版本号
- 产物名由 Inno 自动生成：`GuatNet-v<版本>-win-x64-setup.exe`

## 构建

```bash
go build -ldflags="-s -w -H=windowsgui" -o guatnet.exe .
ISCC.exe installer\guatnet.iss        # 输出到 dist\
```

- ISCC 不在 PATH，实际路径：`%LOCALAPPDATA%\Programs\Inno Setup 6\ISCC.exe`
- 替换 `assets/icon.ico` 后需重生成图标资源：
  `rsrc -arch amd64 -ico assets/icon.ico -o rsrc_windows_amd64.syso`
- `ui/index.html` 和 `assets/icon.ico` 通过 `go:embed` 编进 exe，改完必须重新 `go build` 才生效
- 有少量单元测试：`go test ./...`；编译与测试通过是最低验证

## 架构

单包 Go 程序（`package main`），无框架，仅支持 Windows：

- 依赖：`energye/systray`（托盘）、`jchv/go-webview2`（界面）、`golang.org/x/sys/windows`（syscall/注册表）。运行需要系统装有 WebView2 Runtime
- 入口 `main.go`，三个并发单元：
  - 主 goroutine 跑 `systray.Run`（托盘菜单）
  - `go a.daemon()`：探测 → 认证 → 保活循环
  - `go runUI()`：`runtime.LockOSThread` 后创建 WebView2 窗口（窗口与消息循环必须同线程）
- 启动时用 `Local\GuatNet-single-instance` 命名互斥量保证单实例（`singleinstance_windows.go`），第二个实例会把已有窗口叫到前台后退出
- 启动约 3 秒后在后台检查一次更新（`update.go`），失败静默；启动自动检查发现新版时前端弹一次窗（每次启动最多一次），手动检查只更新关于页；用户确认后应用内下载 setup 并启动安装程序，不打开浏览器
- 更新通道顺序（`update.go` 的 `ghProxyBases` / `updateSources()`）：**gh-proxy.com → gh-proxy.org → GitHub 直连**。前两个是第三方 GitHub 加速代理，不是 GitHub 官方服务；每个源单次超时 5 秒。检查通过 `https://gh-proxy.com/https://api.github.com/...` 转发，下载通过 `https://gh-proxy.com/https://github.com/...` 转发
- 应用内更新的安全校验：`isAllowedDownloadURL` 只允许 GitHub 官方 HTTPS 域名和 `ghProxyBases` 里的代理域名（重定向也逐跳校验）；`buildDownloadCandidates` 为资产地址生成 `[gh-proxy.com, gh-proxy.org, GitHub直连]` 候选，`downloadToTemp` 依次尝试并用同一份期望摘要校验；摘要来自命中的 Release API 响应（经代理时即代理转发的内容），没有摘要或不符就拒绝执行并删掉临时文件
- **披露要求**：使用第三方代理必须在首次使用须知、设置「关于」页隐私说明、更新提示和 README 里说明——代理会看到 IP、User-Agent 和访问的 GitHub URL，但更新请求不带账号密码；界面会显示本次命中的线路（`updateChannel` 状态字段）
- 前端是单文件 `ui/index.html`，无构建步骤、无 npm 依赖
- 跨线程共享状态只有两处，新增共享数据必须走锁：
  - `App.cfg`（`sync.RWMutex`，`Config()` / `setConfig()`）
  - `AppState`（`sync.Mutex`，状态、在线时长、重连次数、错误、日志环形缓冲 `maxLogLines=200`）
- 平台相关代码用 `//go:build windows` 隔离：`win32.go`（user32/dwmapi syscall）、`autostart_windows.go`、`secret_windows.go`（DPAPI 密码加解密）、`webview_ui.go`

### 前后端通信（`webview_ui.go`）

`w.Bind(...)` 暴露给 `window.*`，前端每秒轮询 `state`：

| 绑定 | 作用 |
|---|---|
| `state` | 返回 `uiState` JSON 快照（`state.go`，字段名须与 index.html 一致） |
| `save` | 接收 JSON 保存配置，成功后立刻 `Force()` 重新认证；`password` 缺失=保持，空串=清空 |
| `password` | 按需返回已保存密码（打开设置时调用，不进每秒快照） |
| `checkUpdate` | 手动检查最新 Release（gh-proxy → GitHub 直连） |
| `downloadUpdate` | 按候选地址下载 setup 到临时目录并校验 SHA-256，成功后启动安装程序并退出（见 `update.go`） |
| `reconnect` | `App.Force()` |
| `drag` / `minimize` / `hide` / `quit` | 无边框窗口控制 |
| `openURL` | 仅允许 `https://github.com/` 前缀 |
| `firstRun` | 标记使用须知已读 |

托盘与界面按钮共用同一个 `Force()` 通道（带缓冲，非阻塞）。

### 认证与探测（`auth.go` / `probe.go`）

- 认证走经典 Dr.COM GET `/drcom/login`，运营商以 `R3=<isp>` 提交（0 校园网 / 1 电信 / 2 联通 / 3 移动 / 4 广电）
- **参数顺序有坑**：`DDDDD`、`upass` 必须排在 `0MKKey` 之前，否则服务端返回 203
- 响应用正则从 JSONP 取 `result`/`msg`：`result=1`、msg 含「成功」或「已在线」都算成功
- 探测**不用** `generate_204`：连手机热点也会返回 204，会被误判成已联网。改为请求网关首页，用页面里的 `uid`（或注销页标题）判断会话，得到三态：`campusUnreachable` / `campusLoggedOut` / `campusLoggedIn`
- **会话账号核对**（`account.go`）：门户首页的 `uid` 就是会话账号。`campusLoggedIn` 时用 `sessionMismatch()` 和配置账号比对（去空白、忽略大小写、丢掉 `@` 后缀）；不一致只提示不自动顶号：状态卡变黄、打码显示他人账号、前端每次启动弹一次确认框，用户点「用本机账号重新认证」才走 `Force()`。提交认证后 `mismatchGrace=30s` 内不判定不一致，避免门户还没刷新就误报
- 门户对短时间重复登录会强制注销并冷却，因此：
  - `minLoginGap=45s` 内不重复提交认证：**每次真实 HTTP 提交**前都由 `tryLogin` 检查 `cooldownRemaining()`（`lastLogin` 在提交时更新）；`tryLogin` 一次只提交一次，重试靠 daemon 下一轮探测重新进入，所以不会绕过冷却
  - 门户明确返回业务拒绝（`result` 非 1，如密码错误）后 `loginRejected=true`，**暂停自动重试**；只有用户改配置（`loginRejectCfg` 与当前配置不同）或主动 `Force()` 才再试一次。网络错误/HTTP 非 200/无 `result` 的异常页面按临时故障处理，冷却后继续尝试
  - 认证成功后要等门户生效（`verifyTries × verifyGap`）再下结论，期间探测失败不代表认证失败；复探必须用 `probeResult.belongsToAccount(cfg.Account)` 确认会话账号属于本机（`uid` 为空/仅注销页标题时沿用旧逻辑视为在线）
  - `Force` 分支在账号或密码为空时直接跳过认证；`waitVerify` 的复探等待可被 `Force()` 提前唤醒（信号会放回队列交给主循环）
  - daemon 顶部与 `Force` 分支都维护状态：冷却/门户不可达时按探测结果把状态设为离线或在线，并保留 `lastError`（`setStatus` 不再清错误；前端在线时若 `lastError` 非空也显示它）
- 明文密码只允许出现在 `buildURL()` 发出的请求里；写日志一律用 `maskedURL()`

### 配置与存储（`config.go`）

- 存放位置二选一：
  - **便携模式**：exe 同目录已存在 `config.json` → 配置和日志都放 exe 目录（绿色版/调试）
  - **安装模式**：否则写 `%APPDATA%\guatnet\`（`Program Files` 只读）
- 保存用 `.tmp` + rename 原子写入；`normalize()` 负责补默认值
- 密码在磁盘上使用 Windows DPAPI（`CryptProtectData`，当前用户作用域）加密，写入 `passwordEnc`（`dpapi:v1:<base64>`），明文 `password` 字段恒为空串；加密失败直接报错、绝不退化成写明文。旧版明文 `password` 仍可读入（`legacyPassword` 标记），启动后立刻重新保存迁移。`secret_windows.go` 负责加解密
- `jsVersion` / `probeURL` / `failThreshold` / `portalPort` 已废弃，仅为兼容旧配置保留，不要再扩展或依赖；认证固定走 80 端口 `/drcom/login`
- 开机自启写 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`；`autoStartEnabled()` 会把注册表值和当前 exe 路径比对，换了安装位置就视为未启用。卸载脚本 `CurUninstallStepChanged` 会无条件删掉该值（覆盖"安装时没勾选、之后在通用设置里开启"的情况）

### Windows 细节（`win32.go`）

- `enableDPIAwareness()` 必须在**任何窗口创建之前**调用，否则高分屏上界面被系统拉伸、字发虚
- 窗口去掉系统标题栏/边框，拖动靠 `dragWindow()` 发 `WM_NCLBUTTONDOWN` 伪装成按标题栏
- 托盘退出先 `shutdownUI()` 让界面线程销毁 WebView（2 秒兜底），再关日志、`os.Exit`
- 尺寸换算：配置里是逻辑像素，`CreateWindowEx` 要物理像素，按 `systemDPI()/96` 乘缩放比

## 注意事项

- 账号密码只存在于 `%APPDATA%\guatnet\`（便携模式在 exe 目录），密码加密存储，绝不写进代码、日志或提交
- 文档和截图里的账号一律用假号（如 `202400000000`）
- 仓库根目录的 `guatnet.exe`、`dist/`、`config.json`、`*.log` 都是构建产物或本地数据，已被 gitignore，不要提交
- 已知限制：Alt+F4 关窗会销毁 WebView；只适配 Dr.COM，换认证系统需改 `auth.go` 的接口与参数
