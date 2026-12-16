package server

import (
	"context"
	"encoding/json"
	"errors"

	"gofile/internal/model"
	"gofile/internal/mysqlstore"
	"gofile/internal/profiles"
	"gofile/internal/remote"
	"gofile/internal/secrets"
)

const (
	profileRemote       = "remote"
	profileMySQL        = "mysql"
	profileSubscription = "subscription"
)

type remoteSecret struct {
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"privateKey,omitempty"`
}

type mysqlSecret struct {
	Password string `json:"password,omitempty"`
}

// saveRemoteProfile 把远程连接的密码/私钥迁移到钥匙串，并把不含秘密的配置
// 写入 profiles。钥匙串不可用或内容未落入钥匙串时不保存 profiles（避免留下
// 缺少凭据、无法重连的配置），也返回未修改的 info。
func (s *Server) saveRemoteProfile(info model.RemoteInfo, config remote.Config) model.RemoteInfo {
	payload, _ := json.Marshal(remoteSecret{Password: config.Password, PrivateKey: config.PrivateKey})
	reference, storage, err := s.secrets.Put(profileRemote, string(payload))
	if err != nil || storage != secrets.StorageKeyring {
		return info
	}
	config.Password = ""
	config.PrivateKey = ""
	encoded, _ := json.Marshal(config)
	if err := s.profiles.Add(profiles.Record{Kind: profileRemote, ID: info.ID, SecretRef: reference, Config: encoded}); err != nil {
		_ = s.secrets.Delete(reference)
		return info
	}
	info.CredentialStorage = secrets.StorageKeyring
	s.remotes.SetCredentialStorage(info.ID, secrets.StorageKeyring)
	return info
}

// saveMySQLProfile 与 saveRemoteProfile 类似，只把 MySQL 密码交给钥匙串，
// 其余连接参数（不含密码）保存到 profiles。
func (s *Server) saveMySQLProfile(info model.RemoteInfo, config mysqlstore.Config) model.RemoteInfo {
	payload, _ := json.Marshal(mysqlSecret{Password: config.Password})
	reference, storage, err := s.secrets.Put(profileMySQL, string(payload))
	if err != nil || storage != secrets.StorageKeyring {
		return info
	}
	config.Password = ""
	encoded, _ := json.Marshal(config)
	if err := s.profiles.Add(profiles.Record{Kind: profileMySQL, ID: info.ID, SecretRef: reference, Config: encoded}); err != nil {
		_ = s.secrets.Delete(reference)
		return info
	}
	info.CredentialStorage = secrets.StorageKeyring
	s.mysql.SetCredentialStorage(info.ID, secrets.StorageKeyring)
	return info
}

// reconnectProfile 用已保存的 profiles 记录与钥匙串凭据重新连接。
// 如果该 ID 当前已经连接，直接返回现有信息（不重复建立连接）；
// profiles 记录缺失、秘密读取失败或凭据解析失败都会返回明确错误。
// 凭据存储位置通过管理器的加锁 setter 更新，避免与 List 的数据竞争。
func (s *Server) reconnectProfile(kind, identifier string) (model.RemoteInfo, error) {
	if kind == profileRemote {
		for _, info := range s.remotes.List() {
			if info.ID == identifier {
				return info, nil
			}
		}
	}
	if kind == profileMySQL {
		for _, info := range s.mysql.List() {
			if info.ID == identifier {
				return info, nil
			}
		}
	}
	record, err := s.profiles.Get(kind, identifier)
	if err != nil {
		return model.RemoteInfo{}, err
	}
	payload, err := s.secrets.Get(record.SecretRef)
	if err != nil {
		return model.RemoteInfo{}, errors.New("无法从钥匙串读取凭据，请重新连接或重新导入")
	}
	switch kind {
	case profileRemote:
		var config remote.Config
		if err := json.Unmarshal(record.Config, &config); err != nil {
			return model.RemoteInfo{}, err
		}
		var secret remoteSecret
		if err := json.Unmarshal([]byte(payload), &secret); err != nil {
			return model.RemoteInfo{}, errors.New("钥匙串中的远程凭据无效")
		}
		config.Password = secret.Password
		config.PrivateKey = secret.PrivateKey
		info, err := s.remotes.ConnectWithID(context.Background(), config, identifier)
		if err != nil {
			return model.RemoteInfo{}, err
		}
		info.CredentialStorage = secrets.StorageKeyring
		s.remotes.SetCredentialStorage(identifier, secrets.StorageKeyring)
		return info, nil
	case profileMySQL:
		var config mysqlstore.Config
		if err := json.Unmarshal(record.Config, &config); err != nil {
			return model.RemoteInfo{}, err
		}
		var secret mysqlSecret
		if err := json.Unmarshal([]byte(payload), &secret); err != nil {
			return model.RemoteInfo{}, errors.New("钥匙串中的 MySQL 凭据无效")
		}
		config.Password = secret.Password
		info, err := s.mysql.ConnectWithID(context.Background(), config, identifier)
		if err != nil {
			return model.RemoteInfo{}, err
		}
		info.CredentialStorage = secrets.StorageKeyring
		s.mysql.SetCredentialStorage(identifier, secrets.StorageKeyring)
		return info, nil
	default:
		return model.RemoteInfo{}, errors.New("保存的位置类型无效")
	}
}

// removeProfile 删除 profiles 记录及其钥匙串条目。先删记录再删秘密，
// 若秘密删除失败会把记录恢复，避免出现“配置已删但钥匙串仍残留”的不一致。
func (s *Server) removeProfile(kind, identifier string) error {
	record, err := s.profiles.Get(kind, identifier)
	if err != nil {
		return err
	}
	if err := s.profiles.Delete(kind, identifier); err != nil {
		return err
	}
	if err := s.secrets.Delete(record.SecretRef); err != nil {
		_ = s.profiles.Add(record)
		return errors.New("无法删除钥匙串凭据，保存的位置已保留")
	}
	return nil
}

// remoteInfos 返回已连接位置与仅保存了配置的位置；保存的位置通过 ProfileInfo
// 标记 Connected=false，并沿用配置中的协议/安全信息展示。
func (s *Server) remoteInfos() []model.RemoteInfo {
	infos := s.remotes.List()
	connected := make(map[string]struct{}, len(infos))
	for _, info := range infos {
		connected[info.ID] = struct{}{}
	}
	for _, record := range s.profiles.List(profileRemote) {
		if _, ok := connected[record.ID]; ok {
			continue
		}
		var config remote.Config
		if json.Unmarshal(record.Config, &config) == nil {
			infos = append(infos, remote.ProfileInfo(config, record.ID, secrets.StorageKeyring))
		}
	}
	return infos
}

// mysqlInfos 返回已连接与仅保存配置的 MySQL 位置。
func (s *Server) mysqlInfos() []model.RemoteInfo {
	infos := s.mysql.List()
	connected := make(map[string]struct{}, len(infos))
	for _, info := range infos {
		connected[info.ID] = struct{}{}
	}
	for _, record := range s.profiles.List(profileMySQL) {
		if _, ok := connected[record.ID]; ok {
			continue
		}
		var config mysqlstore.Config
		if json.Unmarshal(record.Config, &config) == nil {
			infos = append(infos, mysqlstore.ProfileInfo(config, record.ID, secrets.StorageKeyring))
		}
	}
	return infos
}
