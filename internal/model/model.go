package model

import "time"

type Entry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"modTime"`
	MIME      string    `json:"mime,omitempty"`
	Symlink   bool      `json:"symlink,omitempty"`
}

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
