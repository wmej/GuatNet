package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestURLQueryEscape(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abcXYZ019-._~", "abcXYZ019-._~"},
		{"p@ss&word=x y+z", "p%40ss%26word%3Dx%20y%2Bz"},
		{"中文", "%E4%B8%AD%E6%96%87"},
		{"a\r\nb", "a%0D%0Ab"},
		{"100%", "100%25"},
	}
	for _, c := range cases {
		if got := urlQueryEscape(c.in); got != c.want {
			t.Errorf("urlQueryEscape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBuildURLKeepsParameterOrder(t *testing.T) {
	c := &DrcomClient{cfg: Config{
		Gateway: "10.1.2.3", Account: "202400000000", Password: "p&ss=word", ISP: 1,
	}}
	u := c.buildURL()
	d := strings.Index(u, "DDDDD=")
	p := strings.Index(u, "upass=")
	k := strings.Index(u, "0MKKey=")
	if d < 0 || p < 0 || k < 0 || !(d < p && p < k) {
		t.Fatalf("参数顺序不对（DDDDD/upass 必须在 0MKKey 之前）：%s", c.maskedURL())
	}
	if !strings.Contains(u, "upass=p%26ss%3Dword&") {
		t.Fatalf("密码未正确转义：%s", c.maskedURL())
	}
	if !strings.Contains(u, "R3=1&") {
		t.Fatalf("运营商未通过 R3 提交：%s", c.maskedURL())
	}
}

func TestLoginParsesEscapedMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`dr1003({"result":0,"msg":"密码\"错误\""})`))
	}))
	defer srv.Close()

	cfg := Config{Gateway: strings.TrimPrefix(srv.URL, "http://"), Account: "202400000000", Password: "x"}
	res, err := (&DrcomClient{cfg: cfg, http: srv.Client()}).Login()
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("result=0 不应算成功")
	}
	if res.Code != "0" || res.Msg != `密码"错误"` {
		t.Fatalf("解析结果 = %+v", res)
	}
}

func TestLoginRejectsNon200Status(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`dr1003({"result":1,"msg":"成功"})`))
	}))
	defer srv.Close()

	cfg := Config{Gateway: strings.TrimPrefix(srv.URL, "http://"), Account: "202400000000", Password: "x"}
	res, err := (&DrcomClient{cfg: cfg, http: srv.Client()}).Login()
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("HTTP 500 应作为错误返回，实际：%v", err)
	}
	if res.OK {
		t.Fatal("HTTP 500 不应被当成认证成功")
	}
}
