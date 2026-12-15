package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveConfigEncryptsPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := defaultConfig()
	cfg.Account = "202400000000"
	cfg.Password = "p@ss 中文 & word"

	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, cfg.Password) || strings.Contains(text, "p@ss") {
		t.Fatalf("config.json 里不应再有明文密码：%s", text)
	}
	if !strings.Contains(text, `"password": ""`) {
		t.Fatalf("明文字段应写空：%s", text)
	}
	if !strings.Contains(text, `"passwordEnc": "dpapi:v1:`) {
		t.Fatalf("应写入 DPAPI 密文：%s", text)
	}

	got, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != cfg.Password {
		t.Fatalf("读回密码 = %q, want %q", got.Password, cfg.Password)
	}
	if got.legacyPassword {
		t.Fatal("DPAPI 配置不应被标成旧版明文")
	}
}

func TestLoadLegacyPlaintextIsMigrated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"account":"202400000000","password":"legacy-pass","gateway":"10.1.2.3"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "legacy-pass" {
		t.Fatalf("旧版明文应能读入，实际 %q", cfg.Password)
	}
	if !cfg.legacyPassword {
		t.Fatal("旧版明文应被标记为待迁移")
	}

	// 启动迁移走的就是 saveConfig(path, cfg)
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "legacy-pass") {
		t.Fatalf("迁移后不应残留明文：%s", raw)
	}
	reloaded, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Password != "legacy-pass" || reloaded.legacyPassword {
		t.Fatalf("迁移后读回异常：password=%q legacy=%v", reloaded.Password, reloaded.legacyPassword)
	}
}

func TestSaveConfigClearsStoredPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := defaultConfig()
	cfg.Password = "to-be-cleared"
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}

	cfg.Password = ""
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "passwordEnc") {
		t.Fatalf("清空密码后不应残留密文：%s", raw)
	}
	got, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != "" {
		t.Fatalf("密码应已清空，实际 %q", got.Password)
	}
}

func TestLoadConfigRejectsBadCipher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"passwordEnc":"dpapi:v1:!!!notbase64"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil || !strings.Contains(err.Error(), "解密") {
		t.Fatalf("坏密文应返回解密错误，实际：%v", err)
	}
}
