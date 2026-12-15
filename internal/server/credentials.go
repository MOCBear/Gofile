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
	if connection, err := s.remotes.Get(info.ID); err == nil {
		connection.CredentialStorage = secrets.StorageKeyring
	}
	return info
}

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
	if connection, err := s.mysql.Get(info.ID); err == nil {
		connection.CredentialStorage = secrets.StorageKeyring
	}
	return info
}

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
		if connection, err := s.remotes.Get(identifier); err == nil {
			connection.CredentialStorage = secrets.StorageKeyring
		}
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
		if connection, err := s.mysql.Get(identifier); err == nil {
			connection.CredentialStorage = secrets.StorageKeyring
		}
		return info, nil
	default:
		return model.RemoteInfo{}, errors.New("保存的位置类型无效")
	}
}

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
