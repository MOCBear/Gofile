//go:build windows

package main

import (
	"context"
	"os"
)

// watchDesktopParent 在由桌面外壳拉起时等待父进程句柄：桌面外壳崩溃或被强制结束后
// 句柄进入有信号状态，随后取消 ctx，触发服务优雅关闭。
func watchDesktopParent(ctx context.Context, cancel context.CancelFunc) {
	parentPID, ok := parseDesktopParentPID()
	if !ok {
		return
	}
	// Windows 上 os.Getppid 通过进程快照查询父 PID；查询失败时返回 -1。
	// 查询成功但与传入值不一致时说明不是桌面外壳直接拉起，不启用看护。
	if ppid := os.Getppid(); ppid > 1 && ppid != parentPID {
		return
	}
	parent, err := os.FindProcess(parentPID)
	if err != nil {
		return
	}
	go func() {
		// 父进程退出后 Wait 返回；ctx 被取消时继续等待也没有副作用，
		// 因为本进程随后会结束。
		_, _ = parent.Wait()
		cancel()
	}()
	_ = ctx
}
