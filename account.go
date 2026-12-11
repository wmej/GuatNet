package main

import "strings"

// 这一组函数只回答一个问题：门户当前的在线会话，是不是本机配置的那个账号。
//
// 门户首页里的 uid 就是会话账号（学号）。之前只判断"有没有 uid"，
// 所以别人用其他账号登录过、或旧会话还没过期时，程序也会显示"已连接"，
// 但实际上用的不是本机保存的账号。

// normalizeAccount 把门户 uid 和配置里的账号拉到同一形态再比较：
// 去掉首尾空白、转小写、丢掉 @ 后面的运营商后缀（Dr.COM 常见 user@telecom）。
// 只做这几步，不做补零之类会误判的猜测。
func normalizeAccount(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// sameAccount 判断两个账号是否同一个。任一侧为空都算"不确定"，返回 false。
func sameAccount(uid, configured string) bool {
	a, b := normalizeAccount(uid), normalizeAccount(configured)
	return a != "" && b != "" && a == b
}

// maskAccount 给界面/日志用的打码：保留前 4 位和后 2 位。
// 太短的账号整体打码，避免掩码本身泄漏信息。
// 这里只去空白和 @ 后缀，不改大小写——打码结果要能和原账号对得上。
func maskAccount(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	n := len(r)
	switch {
	case n == 0:
		return ""
	case n <= 6:
		return strings.Repeat("*", n)
	default:
		return string(r[:4]) + strings.Repeat("*", n-6) + string(r[n-2:])
	}
}

// sessionMismatch 返回打码后的"他人账号"；会话属于本机账号、
// 或信息不足（uid 为空、还没配置账号）时返回空串。
func sessionMismatch(uid, configured string) string {
	if uid == "" || configured == "" || sameAccount(uid, configured) {
		return ""
	}
	return maskAccount(uid)
}
