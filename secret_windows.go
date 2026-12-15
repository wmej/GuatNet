//go:build windows

package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 密码加密：Windows DPAPI（CryptProtectData，默认当前用户作用域）。
//
// 它保护的是"config.json 被拷走/同步到别的机器"这类泄露：密文只有同一台机器上
// 同一个 Windows 用户才能解开。同一用户下运行的程序仍可解密，不能替代系统账户防护。
const passwordCipherPrefix = "dpapi:v1:"

var (
	crypt32                = windows.NewLazySystemDLL("crypt32.dll")
	procCryptProtectData   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32.NewProc("CryptUnprotectData")
	procLocalFree          = kernel32.NewProc("LocalFree")
)

const cryptProtectUIForbidden = 0x01

type dataBlob struct {
	cbData uint32
	pbData *byte
}

// cryptData 调 CryptProtectData / CryptUnprotectData。返回的缓冲区由系统分配，
// 复制出来后用 LocalFree 释放。
func cryptData(in []byte, protect bool) ([]byte, error) {
	if len(in) == 0 {
		return nil, errors.New("密码为空")
	}
	inBlob := dataBlob{cbData: uint32(len(in)), pbData: &in[0]}
	var out dataBlob

	var r uintptr
	var callErr error
	if protect {
		r, _, callErr = procCryptProtectData.Call(
			uintptr(unsafe.Pointer(&inBlob)), 0, 0, 0, 0,
			cryptProtectUIForbidden, uintptr(unsafe.Pointer(&out)))
	} else {
		r, _, callErr = procCryptUnprotectData.Call(
			uintptr(unsafe.Pointer(&inBlob)), 0, 0, 0, 0,
			cryptProtectUIForbidden, uintptr(unsafe.Pointer(&out)))
	}
	if r == 0 {
		return nil, fmt.Errorf("DPAPI 调用失败：%w", callErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))

	res := make([]byte, out.cbData)
	copy(res, unsafe.Slice(out.pbData, out.cbData))
	return res, nil
}

// protectPassword 把明文密码加密成可写进 config.json 的 token。
func protectPassword(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	enc, err := cryptData([]byte(plain), true)
	if err != nil {
		return "", err
	}
	return passwordCipherPrefix + base64.StdEncoding.EncodeToString(enc), nil
}

// unprotectPassword 解开 protectPassword 生成的 token。
func unprotectPassword(token string) (string, error) {
	if !strings.HasPrefix(token, passwordCipherPrefix) {
		return "", errors.New("不支持的密码密文格式")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(token, passwordCipherPrefix))
	if err != nil || len(raw) == 0 {
		return "", errors.New("密码密文损坏")
	}
	plain, err := cryptData(raw, false)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
