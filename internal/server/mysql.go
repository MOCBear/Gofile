package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"

	"gofile/internal/mysqlstore"
	"gofile/internal/settings"
)

// mysqlEnabled 检查设置中的 MySQL 功能总开关，禁用时写入 403 并返回 false。
func (s *Server) mysqlEnabled(w http.ResponseWriter) bool {
	if !s.preferences.Get().MySQLEnabled {
		writeError(w, errors.New("MySQL 管理功能已在设置中禁用"), http.StatusForbidden)
		return false
	}
	return true
}

// mysqlContext 为单次 MySQL 请求创建带超时的 context，超时来自设置。
func (s *Server) mysqlContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), time.Duration(s.preferences.Get().QueryTimeoutSeconds)*time.Second)
}

// writeMySQLError 统一 MySQL 错误响应；400 状态使用 mysqlstore.PublicError
// 隐藏驱动/SQL 细节，其余状态沿用通用映射。
func writeMySQLError(w http.ResponseWriter, err error) {
	status := errorStatus(err)
	if status == http.StatusBadRequest {
		err = mysqlstore.PublicError(err)
	}
	writeError(w, err, status)
}

func (s *Server) handleMySQLCapabilities(w http.ResponseWriter, r *http.Request) {
	_, err := exec.LookPath("mysql")
	sockets := make([]string, 0)
	for _, candidate := range []string{"/tmp/mysql.sock", "/var/run/mysqld/mysqld.sock", "/run/mysqld/mysqld.sock"} {
		if info, statErr := os.Stat(candidate); statErr == nil && info.Mode()&os.ModeSocket != 0 {
			sockets = append(sockets, candidate)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"localClient": err == nil, "sockets": sockets, "settings": s.preferences.Get()})
}

func (s *Server) handleMySQLConnections(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.mysqlInfos())
	case http.MethodPost:
		var config mysqlstore.Config
		if !decodeJSON(w, r, &config) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		info, err := s.mysql.Connect(ctx, config)
		if err != nil {
			writeMySQLError(w, err)
			return
		}
		info = s.saveMySQLProfile(info, config)
		writeJSON(w, http.StatusCreated, info)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleMySQLDisconnect(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	if err := s.mysql.Disconnect(r.PathValue("id")); err != nil {
		writeMySQLError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) mysqlConnection(r *http.Request) (*mysqlstore.Connection, error) {
	return s.mysql.Get(r.URL.Query().Get("id"))
}

func (s *Server) handleMySQLDatabases(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	objects, next, err := connection.Databases(ctx, cursor, limit)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": objects, "nextCursor": next, "hasMore": next != ""})
}

func (s *Server) handleMySQLTables(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	objects, next, err := connection.Tables(ctx, r.URL.Query().Get("database"), cursor, limit)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": objects, "nextCursor": next, "hasMore": next != ""})
}

func (s *Server) handleMySQLMetadata(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	columns, err := connection.Metadata(ctx, r.URL.Query().Get("database"), r.URL.Query().Get("table"))
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"columns": columns})
}

// handleMySQLRows 处理行数据读取或行级 INSERT/UPDATE/DELETE。
// 写操作需要设置中启用 MySQLWrites，并在 mysqlstore 内校验主键与影响行数。
func (s *Server) handleMySQLRows(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	if r.Method == http.MethodPost {
		if !s.preferences.Get().MySQLWrites {
			writeError(w, errors.New("MySQL 写操作已在设置中禁用"), http.StatusForbidden)
			return
		}
		var change mysqlstore.RowChange
		if !decodeJSON(w, r, &change) {
			return
		}
		ctx, cancel := s.mysqlContext(r)
		defer cancel()
		var result mysqlstore.WriteResult
		switch change.Action {
		case "insert":
			result, err = connection.InsertRow(ctx, change)
		case "update":
			result, err = connection.UpdateRow(ctx, change)
		case "delete":
			if !s.preferences.Get().MySQLWrites {
				err = errors.New("MySQL 写操作已禁用")
			} else {
				result, err = connection.DeleteRow(ctx, change)
			}
		default:
			err = errors.New("未知行操作")
		}
		if err != nil {
			writeMySQLError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	page, err := connection.Rows(ctx, r.URL.Query().Get("database"), r.URL.Query().Get("table"), cursor, limit)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// handleMySQLQuery 执行只读 SQL 请求；校验与危险语句拦截在 mysqlstore.validateSQL。
func (s *Server) handleMySQLQuery(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	var req mysqlstore.SQLRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	results, err := connection.QuerySQL(ctx, req)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleMySQLExecute 执行写 SQL 请求，需要 MySQLWrites 开启；
// 原子事务、破坏性确认与显式事务控制拦截由 mysqlstore 负责。
func (s *Server) handleMySQLExecute(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	if !s.preferences.Get().MySQLWrites {
		writeError(w, errors.New("MySQL 写操作已在设置中禁用"), http.StatusForbidden)
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	var req mysqlstore.SQLRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	results, err := connection.ExecuteSQL(ctx, req)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleMySQLRelations(w http.ResponseWriter, r *http.Request) {
	if !s.mysqlEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	ctx, cancel := s.mysqlContext(r)
	defer cancel()
	relations, err := connection.Relations(ctx, r.URL.Query().Get("database"))
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"relations": relations})
}

func (s *Server) analysisEnabled(w http.ResponseWriter) bool {
	if !s.mysqlEnabled(w) {
		return false
	}
	if !s.preferences.Get().AnalysisEnabled {
		writeError(w, errors.New("数据分析已在设置中禁用"), http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) handleMySQLProfile(w http.ResponseWriter, r *http.Request) {
	if !s.analysisEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	sample, _ := strconv.Atoi(r.URL.Query().Get("sampleSize"))
	ctx, cancel := context.WithTimeout(r.Context(), mysqlstore.AnalysisTimeout())
	defer cancel()
	profile, err := connection.Profile(ctx, r.URL.Query().Get("database"), r.URL.Query().Get("table"), sample)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, profile)
}

func (s *Server) analysisRequest(r *http.Request) mysqlstore.AnalysisRequest {
	sample, _ := strconv.Atoi(r.URL.Query().Get("sampleSize"))
	return mysqlstore.AnalysisRequest{Database: r.URL.Query().Get("database"), Table: r.URL.Query().Get("table"), X: r.URL.Query().Get("x"), Y: r.URL.Query().Get("y"), Category: r.URL.Query().Get("category"), Metric: r.URL.Query().Get("metric"), MetricColumn: r.URL.Query().Get("metricColumn"), SampleSize: sample}
}

func (s *Server) handleMySQLHeatmap(w http.ResponseWriter, r *http.Request) {
	if !s.analysisEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mysqlstore.AnalysisTimeout())
	defer cancel()
	cells, err := connection.Heatmap(ctx, s.analysisRequest(r))
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cells": cells})
}

func (s *Server) handleMySQLDistribution(w http.ResponseWriter, r *http.Request) {
	if !s.analysisEnabled(w) {
		return
	}
	connection, err := s.mysqlConnection(r)
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mysqlstore.AnalysisTimeout())
	defer cancel()
	values, err := connection.Distribution(ctx, s.analysisRequest(r))
	if err != nil {
		writeMySQLError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"values": values})
}

// handleSettings 读取或更新服务端设置。启用完整订阅核心前要求核心已经安装；
// 更新成功后立即把 MySQL 功能开关、连接数上限等应用到管理器。
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.preferences.Get())
	case http.MethodPut:
		var value settings.Settings
		if !decodeJSON(w, r, &value) {
			return
		}
		if value.FullSubscriptionCore && !s.proxyCore.Installed() {
			writeError(w, errors.New("完整订阅核心尚未安装"), http.StatusBadRequest)
			return
		}
		if err := s.preferences.Update(value); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		s.mysql.Configure(value.MySQLEnabled, value.MySQLWrites, value.AnalysisEnabled, value.MaxConnections)
		writeJSON(w, http.StatusOK, value)
	default:
		methodNotAllowed(w)
	}
}

// Close 释放服务持有的 MySQL 连接、下载网络连接/核心进程等资源，
// 在 HTTP 服务优雅关闭流程中调用。
func (s *Server) Close() {
	if s.mysql != nil {
		s.mysql.Close()
	}
	if s.downloadNetwork != nil {
		_ = s.downloadNetwork.Close()
	}
}
