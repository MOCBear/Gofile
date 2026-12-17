//go:build !windows

package main

import (
	"context"
	"os"
	"time"
)

// watchDesktopParent 在由桌面外壳拉起时监视父进程：桌面外壳崩溃或被强制结束后，
// 本进程会被重新托管（ppid 变化）。看护协程随后取消 ctx，触发 HTTP 服务、
// 任务队列和远程连接的优雅关闭，避免留下仍在监听端口的后台 GoFile。
func watchDesktopParent(ctx context.Context, cancel context.CancelFunc) {
	parentPID, ok := parseDesktopParentPID()
	if !ok || os.Getppid() != parentPID {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if os.Getppid() != parentPID {
					cancel()
					return
				}
			}
		}
	}()
}
