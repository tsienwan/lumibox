package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/update"
)

// 检查更新和升级：看状态、切换自动/手动升级、手动检查、立即升级。都只有管理员能用。

type updateReply struct {
	update.Status
	Auto bool `json:"auto"`
}

func (s *Server) updater() (*update.Updater, error) {
	if s.Updater == nil {
		return nil, &apiError{http.StatusNotFound, "not_found", "这个构建不支持检查更新"}
	}
	return s.Updater, nil
}

func (s *Server) writeUpdate(w http.ResponseWriter, u *update.Updater) error {
	return writeJSON(w, updateReply{Status: u.Status(), Auto: s.Settings.Update().Auto})
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	u, err := s.updater()
	if err != nil {
		return err
	}
	return s.writeUpdate(w, u)
}

func (s *Server) handleUpdateSet(w http.ResponseWriter, r *http.Request, by *auth.User) error {
	u, err := s.updater()
	if err != nil {
		return err
	}
	var in settings.Update
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Auto && !u.Status().CanApply {
		return badRequest(u.Status().Reason)
	}
	if err := s.Settings.SetUpdate(in); err != nil {
		return err
	}
	s.Log.Info("修改了升级方式", "auto", in.Auto, "by", by.Name)
	note(r).Targets = []string{"update"}
	return s.writeUpdate(w, u)
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	u, err := s.updater()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := u.Check(ctx); err != nil {
		return &apiError{http.StatusBadGateway, "update_failed", err.Error()}
	}
	return s.writeUpdate(w, u)
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request, by *auth.User) error {
	u, err := s.updater()
	if err != nil {
		return err
	}
	if st := u.Status(); !st.CanApply {
		return badRequest(st.Reason)
	}
	if err := u.Start(15 * time.Minute); err != nil {
		return &apiError{http.StatusConflict, "busy", err.Error()}
	}
	s.Log.Info("手动开始升级", "by", by.Name)
	note(r).Detail = u.Status().Latest
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	return json.NewEncoder(w).Encode(updateReply{Status: u.Status(), Auto: s.Settings.Update().Auto})
}
