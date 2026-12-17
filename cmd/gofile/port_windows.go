//go:build windows

package main

import (
	"errors"
	"syscall"
)

// wsaEADDRINUSE 是 Winsock 的 WSAEADDRINUSE（10048）。syscall 包在 Windows 上
// 只提供人造的 EADDRINUSE 常量，实际监听错误仍是 Winsock 错误码，需要单独判断。
const wsaEADDRINUSE syscall.Errno = 10048

// isAddrInUse 判断监听失败是否由“端口已被占用”造成。
func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, wsaEADDRINUSE)
}
