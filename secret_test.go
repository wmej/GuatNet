//go:build windows

package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestPasswordProtectRoundTrip(t *testing.T) {
	plain := "p@ss 中文 & word"
	token, err := protectPassword(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, passwordCipherPrefix) {
		t.Fatalf("密文缺少版本前缀：%q", token)
	}
	if strings.Contains(token, plain) {
		t.Fatal("密文里不应出现明文")
	}
	got, err := unprotectPassword(token)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("解密得到 %q, want %q", got, plain)
	}
}

func TestPasswordCipherDetectsTamper(t *testing.T) {
	token, err := protectPassword("secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(token, passwordCipherPrefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF
	tampered := passwordCipherPrefix + base64.StdEncoding.EncodeToString(raw)
	if _, err := unprotectPassword(tampered); err == nil {
		t.Fatal("被篡改的密文应解密失败")
	}
}

func TestUnprotectPasswordRejectsBadInput(t *testing.T) {
	for _, bad := range []string{"", "plain", "dpapi:v1:", "dpapi:v2:AAAA", "dpapi:v1:!!!notbase64"} {
		if _, err := unprotectPassword(bad); err == nil {
			t.Errorf("unprotectPassword(%q) 应失败", bad)
		}
	}
}
