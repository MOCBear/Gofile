//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// isAddrInUse 判断监听失败是否由“端口已被占用”造成。
func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}
