package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newLoginTestApp 造一个只用于登录状态机测试的 App（时钟由各测试注入）。
func newLoginTestApp(t *testing.T, cfg Config) *App {
	t.Helper()
	st := newAppState()
	lg, err := newLogger(filepath.Join(t.TempDir(), "test.log"), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lg.Close() })
	return &App{cfg: cfg, st: st, force: make(chan struct{}, 1), log: lg}
}

func stateLastError(s *AppState) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastError
}

func testGateway(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

// 每次真实提交都要过 45 秒冷却，而不是只在第一轮重试前检查一次。
func TestLoginCooldownLimitsEverySubmission(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	cfg := Config{Account: "202400000000", Password: "secret-pass", Gateway: testGateway(srv)}
	a := newLoginTestApp(t, cfg)
	now := time.Unix(1_800_000_000, 0)
	a.now = func() time.Time { return now }
	client := newDrcomClient(cfg)
	probe := newProber(cfg)

	if !a.tryLogin(client, probe, cfg) {
		t.Fatal("首次应提交认证")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("首次提交后请求数 = %d, want 1", got)
	}
	if a.loginRejected {
		t.Fatal("HTTP 503 是临时故障，不应被当成明确的业务拒绝")
	}

	now = now.Add(20 * time.Second)
	if a.tryLogin(client, probe, cfg) {
		t.Fatal("20 秒时不应再次提交")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("冷却期内不应发请求，实际请求数 = %d", got)
	}
	if got := stateLastError(a.st); got != "认证冷却中，请稍候" {
		t.Fatalf("冷却期错误文案 = %q", got)
	}

	now = now.Add(24 * time.Second) // 共 44 秒
	if a.tryLogin(client, probe, cfg) {
		t.Fatal("44 秒时仍不应提交")
	}

	now = now.Add(time.Second) // 共 45 秒
	if !a.tryLogin(client, probe, cfg) {
		t.Fatal("冷却 45 秒后应允许提交")
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("冷却结束后的请求数 = %d, want 2", got)
	}
}

// 门户明确拒绝（result 不是 1）后不自动重试；改配置可立即解除。
func TestExplicitRejectionStopsAutoRetry(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`dr1003({"result":0,"msg":"密码错误"})`))
	}))
	defer srv.Close()

	cfg := Config{Account: "202400000000", Password: "wrong-pass", Gateway: testGateway(srv)}
	a := newLoginTestApp(t, cfg)
	now := time.Unix(1_800_000_000, 0)
	a.now = func() time.Time { return now }
	client := newDrcomClient(cfg)
	probe := newProber(cfg)

	if !a.tryLogin(client, probe, cfg) {
		t.Fatal("首次应提交认证")
	}
	if !a.loginRejected {
		t.Fatal("result=0 应被记为明确拒绝")
	}
	if got := stateLastError(a.st); got != "认证被拒：密码错误" {
		t.Fatalf("错误文案 = %q", got)
	}

	now = now.Add(60 * time.Second)
	if a.tryLogin(client, probe, cfg) {
		t.Fatal("同一配置被拒后不应自动重试")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("被拒暂停期间不应再有请求，实际 = %d", got)
	}
	if got := stateLastError(a.st); got != "认证被拒：密码错误" {
		t.Fatalf("暂停期间应继续显示拒绝原因，实际 = %q", got)
	}

	// 用户改了密码：旧配置的拒绝不应拦住新凭据
	cfg2 := cfg
	cfg2.Password = "new-pass"
	client2 := newDrcomClient(cfg2)
	if !a.tryLogin(client2, probe, cfg2) {
		t.Fatal("改配置后应允许重新尝试")
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("改配置后的请求数 = %d, want 2", got)
	}
}

func TestTryLoginSkipsEmptyCredentials(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`dr1003({"result":0,"msg":"should not be called"})`))
	}))
	defer srv.Close()

	for _, cfg := range []Config{
		{Account: "", Password: "secret-pass", Gateway: testGateway(srv)},
		{Account: "202400000000", Password: "", Gateway: testGateway(srv)},
	} {
		a := newLoginTestApp(t, cfg)
		if a.tryLogin(newDrcomClient(cfg), newProber(cfg), cfg) {
			t.Fatal("账号或密码为空时不应提交认证")
		}
		if got := stateLastError(a.st); got != "未设置账号或密码" {
			t.Fatalf("错误文案 = %q", got)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("空凭据不应发请求，实际 = %d", got)
	}
}

// 门户返回成功后，复探必须确认会话属于本机账号，不能把别人的旧会话当成成功。
func TestLoginVerificationRequiresOwnAccount(t *testing.T) {
	cases := []struct {
		name    string
		uid     string
		wantErr string
	}{
		{"旧的其他账号会话不算通过", "202400000099", "门户已接受，等待生效"},
		{"本机账号会话才算通过", "202400000000", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logins int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/drcom/login" {
					atomic.AddInt32(&logins, 1)
					_, _ = w.Write([]byte(`dr1003({"result":1,"msg":"登录成功"})`))
					return
				}
				_, _ = w.Write([]byte("var uid = '" + tc.uid + "'; var v4ip = '10.0.0.2';"))
			}))
			defer srv.Close()

			cfg := Config{Account: "202400000000", Password: "secret-pass", Gateway: testGateway(srv)}
			a := newLoginTestApp(t, cfg)
			a.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
			a.waitFn = func(time.Duration) bool { return false } // 不真的等 4 秒

			if !a.tryLogin(newDrcomClient(cfg), newProber(cfg), cfg) {
				t.Fatal("应提交认证")
			}
			if got := atomic.LoadInt32(&logins); got != 1 {
				t.Fatalf("登录请求数 = %d, want 1", got)
			}
			if got := stateLastError(a.st); got != tc.wantErr {
				t.Fatalf("复探后的错误文案 = %q, want %q", got, tc.wantErr)
			}
		})
	}
}

// 复探等待期间收到 Force 不能把信号吞掉，要放回队列让主循环处理。
func TestWaitVerifyRequeuesForce(t *testing.T) {
	a := &App{force: make(chan struct{}, 1)}
	a.Force()

	start := time.Now()
	if !a.waitVerify(time.Hour) {
		t.Fatal("waitVerify 应被 Force 提前唤醒")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waitVerify 没有及时返回：%v", elapsed)
	}
	if len(a.force) != 1 {
		t.Fatalf("Force 信号应被放回队列，len = %d", len(a.force))
	}
}
