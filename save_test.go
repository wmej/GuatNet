package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const savePayload = `{"account":"202400000000","password":"pw123456","isp":1,"gateway":"10.1.2.3","autoStart":true}`

// 开机自启失败时必须整体保存失败：不能先把配置写进磁盘、却不更新内存。
func TestSaveFromUIAutoStartFailureDoesNotWriteConfig(t *testing.T) {
	a := newLoginTestApp(t, defaultConfig())
	path := filepath.Join(t.TempDir(), "config.json")
	a.configPathFn = func() string { return path }
	a.writeConfigFn = func(p string, c Config) error { return saveConfig(p, c) }
	a.autoStartFn = func(bool) error { return errors.New("注册表写入失败") }

	msg := a.saveFromUI(savePayload)
	if !strings.Contains(msg, "开机自启失败") {
		t.Fatalf("错误文案 = %q", msg)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("自启失败时不应写入配置文件：%v", err)
	}
	if got := a.Config().Account; got != "" {
		t.Fatalf("自启失败时内存配置不应变化：account=%q", got)
	}
	if len(a.force) != 0 {
		t.Fatal("保存失败不应触发重新认证")
	}
}

func TestSaveFromUIAppliesConfigAndQueuesForce(t *testing.T) {
	a := newLoginTestApp(t, defaultConfig())
	path := filepath.Join(t.TempDir(), "config.json")
	var order []string
	a.configPathFn = func() string { return path }
	a.autoStartFn = func(bool) error { order = append(order, "autostart"); return nil }
	a.writeConfigFn = func(p string, c Config) error {
		order = append(order, "config")
		return saveConfig(p, c)
	}

	if msg := a.saveFromUI(savePayload); msg != "" {
		t.Fatalf("保存应成功，实际：%q", msg)
	}
	if !reflect.DeepEqual(order, []string{"autostart", "config"}) {
		t.Fatalf("应先写注册表再落盘配置，实际顺序：%v", order)
	}
	cfg := a.Config()
	if cfg.Account != "202400000000" || cfg.Password != "pw123456" || cfg.ISP != 1 || cfg.Gateway != "10.1.2.3" {
		t.Fatalf("内存配置未更新：%+v", cfg)
	}
	if len(a.force) != 1 {
		t.Fatal("保存成功后应触发一次重新认证")
	}

	onDisk, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.Password != "pw123456" || onDisk.legacyPassword {
		t.Fatalf("落盘后读回异常：password=%q legacy=%v", onDisk.Password, onDisk.legacyPassword)
	}
}
