package main

import "testing"

func TestParsePortalPage(t *testing.T) {
	cases := []struct {
		name    string
		page    string
		wantUID string
		wantIP  string
	}{
		{
			name:    "已登录",
			page:    `<script>var uid = '202400000000'; var v4ip = '10.20.30.40';</script>`,
			wantUID: "202400000000",
			wantIP:  "10.20.30.40",
		},
		{
			name:    "未登录",
			page:    `<html><body>请登录</body></html>`,
			wantUID: "",
			wantIP:  "",
		},
		{
			name:    "uid 为空串",
			page:    `var uid = ''; var v4ip = '10.1.2.3';`,
			wantUID: "",
			wantIP:  "10.1.2.3",
		},
	}

	for _, c := range cases {
		uid, ip := parsePortalPage(c.page)
		if uid != c.wantUID || ip != c.wantIP {
			t.Errorf("%s: parsePortalPage = (%q, %q), want (%q, %q)",
				c.name, uid, ip, c.wantUID, c.wantIP)
		}
	}
}

func TestSameAccount(t *testing.T) {
	cases := []struct {
		uid, configured string
		want            bool
	}{
		{"202400000000", "202400000000", true},
		{"202400000000@telecom", "202400000000", true},
		{"202400000000", "202400000000@telecom", true},
		{" 202400000000 ", "202400000000", true},
		{"User01", "user01", true},
		{"202400000000", "202400000001", false},
		{"", "202400000000", false},
		{"202400000000", "", false},
		{"@telecom", "202400000000", false},
	}

	for _, c := range cases {
		if got := sameAccount(c.uid, c.configured); got != c.want {
			t.Errorf("sameAccount(%q, %q) = %v, want %v", c.uid, c.configured, got, c.want)
		}
	}
}

func TestMaskAccount(t *testing.T) {
	cases := []struct{ in, want string }{
		{"202400000000", "2024******00"},
		{"202400000000@telecom", "2024******00"},
		{"1234567", "1234*67"},
		{"User012", "User*12"},
		{"123456", "******"},
		{"1234", "****"},
		{"", ""},
	}

	for _, c := range cases {
		if got := maskAccount(c.in); got != c.want {
			t.Errorf("maskAccount(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSessionMismatch(t *testing.T) {
	cases := []struct{ uid, configured, want string }{
		{"202400000000", "202400000000", ""},
		{"202400000000@telecom", "202400000000", ""},
		{"", "202400000000", ""},
		{"202400000000", "", ""},
		{"202400000099", "202400000000", "2024******99"},
	}

	for _, c := range cases {
		if got := sessionMismatch(c.uid, c.configured); got != c.want {
			t.Errorf("sessionMismatch(%q, %q) = %q, want %q",
				c.uid, c.configured, got, c.want)
		}
	}
}
