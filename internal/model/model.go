package model

import "time"

// Entry 是本地或远程目录条目的统一表示，前端据此渲染文件列表。
// Path 为管理根/远程根内的相对路径；Directory 表示目标（跟随符号链接后）是否为目录；
// Symlink 表示该路径本身是否为符号链接；Size 为字节数；ModTime 为修改时间。
type Entry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"modTime"`
	MIME      string    `json:"mime,omitempty"`
	Symlink   bool      `json:"symlink,omitempty"`
}

// RemoteInfo 描述一个远程位置（含 MySQL）的对外信息，用于前端连接列表与安全提示。
// Connected 区分当前已连接与仅保存配置；Capabilities 列出该协议支持的操作；
// CredentialStorage 标记凭据当前位于系统钥匙串还是仅内存。
type RemoteInfo struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Protocol          string   `json:"protocol"`
	Root              string   `json:"root"`
	Security          string   `json:"security"`
	Capabilities      []string `json:"capabilities"`
	Connected         bool     `json:"connected"`
	CredentialStorage string   `json:"credentialStorage"`
}
