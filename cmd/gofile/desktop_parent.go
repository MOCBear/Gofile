package main

import (
	"os"
	"strconv"
)

// desktopParentPIDEnv 由 GoFile Desktop 设置，值为桌面外壳进程的 PID。
// 浏览器版或命令行直接运行时不会设置该变量，看护逻辑保持关闭。
const desktopParentPIDEnv = "GOFILE_DESKTOP_PARENT_PID"

// parseDesktopParentPID 解析桌面外壳传入的父进程 PID，仅接受大于 1 的整数。
func parseDesktopParentPID() (int, bool) {
	raw := os.Getenv(desktopParentPIDEnv)
	if raw == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(raw)
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, true
}
