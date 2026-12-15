package main

import (
	"os"
	"regexp"
	"testing"
)

// 版本号有两处手写，改漏一处会导致安装包名、更新检查和界面版本不一致。
func TestInstallerVersionMatchesAppVersion(t *testing.T) {
	b, err := os.ReadFile("installer/guatnet.iss")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^#define\s+MyAppVersion\s+"([^"]+)"`)
	m := re.FindSubmatch(b)
	if m == nil {
		t.Fatal("installer/guatnet.iss 里没有找到 MyAppVersion")
	}
	if got := string(m[1]); got != appVersion {
		t.Fatalf("版本号不一致：version.go=%q guatnet.iss=%q", appVersion, got)
	}
}
