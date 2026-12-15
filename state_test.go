package main

import "testing"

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
