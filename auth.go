package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// DrcomClient 对接经典 Dr.COM 认证接口。
//
// 桂林航天工业学院的门户在 http://10.1.2.3（80 端口），
// 登录走 GET /drcom/login，返回 JSONP：dr1003({"result":..,"msg":".."})。
type DrcomClient struct {
	cfg  Config
	http *http.Client
}

func newDrcomClient(cfg Config) *DrcomClient {
	return &DrcomClient{
		cfg: cfg,
		http: &http.Client{
			Timeout: time.Duration(cfg.LoginTimeoutSec) * time.Second,
		},
	}
}

// buildURL 拼登录地址（经典 Dr.COM 接口，和学校登录页用的完全一致）。
//
// 运营商走 R3：0 校园网 / 1 中国电信 / 2 中国联通 / 3 中国移动 / 4 中国广电。
// 参数顺序有讲究：DDDDD、upass 必须在 0MKKey 之前，否则服务端返回 203。
//
// 返回值含明文密码，只能用于发请求，绝不能进日志。
func (c *DrcomClient) buildURL() string {
	return fmt.Sprintf(
		"http://%s/drcom/login?callback=dr1003&DDDDD=%s&upass=%s"+
			"&0MKKey=123456&R1=0&R2=&R3=%d&R6=0&para=00&v6ip="+
			"&terminal_type=1&lang=zh-cn&jsVersion=4.2.1&v=%d&lang=zh",
		c.cfg.Gateway,
		urlQueryEscape(c.cfg.Account),
		urlQueryEscape(c.cfg.Password),
		c.cfg.ISP,
		time.Now().Unix()%100000,
	)
}

// maskedURL 只用于日志：把密码和账号换成 ***。
func (c *DrcomClient) maskedURL() string {
	return c.redact(c.buildURL())
}

var (
	reUpassValue   = regexp.MustCompile(`(?i)upass=[^&\s"']*`)
	reAccountValue = regexp.MustCompile(`(?i)DDDDD=[^&\s"']*`)
	reURLCred      = regexp.MustCompile(`://[^/@\s]+@`)
)

// maskSecrets 按结构遮掉 URL 参数里的凭据。
// 网络错误的文本里会带完整 URL，光靠调用方替换明文不够。
func maskSecrets(s string) string {
	s = reURLCred.ReplaceAllString(s, "://***@")
	s = reUpassValue.ReplaceAllString(s, "upass=***")
	s = reAccountValue.ReplaceAllString(s, "DDDDD=***")
	return s
}

// redactValues 把明文值（含 URL 编码形式）按字面量替换。
// 太短的值跳过，避免把日志里的普通字符全换掉。
func redactValues(s string, values ...string) string {
	for _, v := range values {
		if len(v) >= 3 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return s
}

// redact 给日志用：遮密码、账号，以及错误信息里带出的完整 URL。
func (c *DrcomClient) redact(s string) string {
	return redactValues(maskSecrets(s),
		c.cfg.Password,
		urlQueryEscape(c.cfg.Password),
		c.cfg.Account,
	)
}

func urlQueryEscape(s string) string {
	// 按 application/x-www-form-urlencoded 的规则做百分号编码：
	// 空格用 %20（不用 +，尽量贴近学校登录页的原始请求），非 ASCII 按 UTF-8 字节编码，
	// 控制字符也一并转义。不能用 url.Values.Encode()：它会按参数名排序，
	// 而 DDDDD/upass 必须排在 0MKKey 前面。
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}

type loginResult struct {
	OK   bool
	Code string
	Msg  string
}

var (
	reResult = regexp.MustCompile(`"result"\s*:\s*"?(-?\d+)"?`)
	reMSG    = regexp.MustCompile(`"msg"\s*:\s*"((?:\\.|[^"\\])*)"`)
)

// Login 发一次认证请求。
func (c *DrcomClient) Login() (loginResult, error) {
	resp, err := c.http.Get(c.buildURL())
	if err != nil {
		return loginResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return loginResult{}, fmt.Errorf("认证接口返回 HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return loginResult{}, err
	}
	raw := strings.TrimSpace(string(body))

	r := loginResult{}
	if m := reResult.FindStringSubmatch(raw); len(m) == 2 {
		r.Code = m[1]
	}
	if m := reMSG.FindStringSubmatch(raw); len(m) == 2 {
		// 按 JSON 字符串规则反转义（如 \"、\uXXXX）；解析失败时退回原样。
		var s string
		if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &s); err == nil {
			r.Msg = s
		} else {
			r.Msg = m[1]
		}
	}

	// 这套接口 result=1 才是成功；另外兼容"已在线"这类结果
	switch {
	case r.Code == "1":
		r.OK = true
	case strings.Contains(r.Msg, "成功") && !strings.Contains(r.Msg, "失败"):
		r.OK = true
	case strings.Contains(r.Msg, "已在线") || strings.Contains(r.Msg, "已经在线"):
		r.OK = true
	}

	if r.Msg == "" {
		r.Msg = summarize(raw)
	}
	return r, nil
}

// summarize 截断响应，避免把整页 HTML 灌进日志。
func summarize(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:160] + "…"
	}
	if s == "" {
		return "(空响应)"
	}
	return s
}
