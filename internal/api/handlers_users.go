package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/maliang/leadstack/internal/auth"
	"github.com/maliang/leadstack/internal/store"
)

// 用户管理字段约束。
const (
	maxUsernameRunes    = 64
	minPasswordRunes    = 8
	maxDisplayNameRunes = 64
	maxPhoneRunes       = 32
	maxUserNotesRunes   = 500
)

// handleListUsers 处理 GET /api/v1/users（admin）。
func (a *API) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.st.ListUsers(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	self := actorID(r)
	names := make([]string, 0, len(users))
	for _, u := range users {
		names = append(names, u.Role)
	}
	roleNames := a.roleDisplayNames(r.Context(), names)
	nowMS := a.nowMS()
	out := make([]userPayload, 0, len(users))
	for _, u := range users {
		out = append(out, userPayload{
			ID: u.ID, Username: u.Username, Role: u.Role, RoleName: roleNames[u.Role],
			DisplayName: u.DisplayName, Phone: u.Phone, Notes: u.Notes,
			Disabled: u.Disabled, CreatedAt: u.CreatedAt, IsSelf: u.ID == self,
			Locked:         u.LockedUntil > nowMS,
			LockedUntil:    u.LockedUntil,
			FailedAttempts: u.FailedAttempts,
		})
	}
	writeData(w, http.StatusOK, out)
}

// handleCreateUser 处理 POST /api/v1/users（admin）。
func (a *API) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		DisplayName string `json:"display_name"`
		Phone       string `json:"phone"`
		Notes       string `json:"notes"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	username := strings.TrimSpace(req.Username)
	if err := validateText("username", username, maxUsernameRunes, true); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	if err := validatePassword(req.Password, "密码"); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if err := validateText("display_name", displayName, maxDisplayNameRunes, false); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	phone := strings.TrimSpace(req.Phone)
	if err := validateText("phone", phone, maxPhoneRunes, false); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	notes := strings.TrimSpace(req.Notes)
	if err := validateText("notes", notes, maxUserNotesRunes, false); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = roleViewer
	}
	exists, rerr := a.roleExists(r.Context(), role)
	if rerr != nil {
		a.internalError(w, r, rerr)
		return
	}
	if !exists {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "role 不存在（须为内置角色或已创建的自定义角色）")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "密码不合法: "+err.Error())
		return
	}
	user := &store.User{
		ID: uuid.NewString(), Username: username, PasswordHash: hash, Role: role,
		DisplayName: displayName, Phone: phone, Notes: notes, CreatedAt: a.nowMS(),
	}
	if err := a.st.CreateUser(r.Context(), user); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("创建用户", "user_id", user.ID, "username", user.Username, "role", user.Role)
	writeData(w, http.StatusCreated, userPayload{
		ID: user.ID, Username: user.Username, Role: user.Role,
		DisplayName: user.DisplayName, Phone: user.Phone, Notes: user.Notes,
		CreatedAt: user.CreatedAt,
	})
}

// handlePatchUser 处理 PATCH /api/v1/users/{id}（admin）。
func (a *API) handlePatchUser(w http.ResponseWriter, r *http.Request) {
	target, err := a.loadUser(w, r)
	if err != nil {
		return
	}
	var req struct {
		Role        *string `json:"role"`
		Disabled    *bool   `json:"disabled"`
		Password    *string `json:"password"`
		DisplayName *string `json:"display_name"`
		Phone       *string `json:"phone"`
		Notes       *string `json:"notes"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.Role == nil && req.Disabled == nil && req.Password == nil &&
		req.DisplayName == nil && req.Phone == nil && req.Notes == nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"至少需要提供 role/disabled/password/display_name/phone/notes 之一")
		return
	}
	upd := store.UserUpdate{}
	if req.DisplayName != nil {
		v := strings.TrimSpace(*req.DisplayName)
		if err := validateText("display_name", v, maxDisplayNameRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.DisplayName = &v
	}
	if req.Phone != nil {
		v := strings.TrimSpace(*req.Phone)
		if err := validateText("phone", v, maxPhoneRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.Phone = &v
	}
	if req.Notes != nil {
		v := strings.TrimSpace(*req.Notes)
		if err := validateText("notes", v, maxUserNotesRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.Notes = &v
	}
	if req.Role != nil {
		role := strings.TrimSpace(*req.Role)
		exists, rerr := a.roleExists(r.Context(), role)
		if rerr != nil {
			a.internalError(w, r, rerr)
			return
		}
		if !exists {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "role 不存在（须为内置角色或已创建的自定义角色）")
			return
		}
		// 降级最后一个 admin 会锁死系统，直接拒绝。
		if target.Role == roleAdmin && role != roleAdmin {
			if err := a.ensureNotLastAdmin(r, target.ID, "不能降级最后一个管理员"); err != nil {
				a.writeStoreError(w, r, err)
				return
			}
		}
		upd.Role = &role
	}
	if req.Disabled != nil {
		if *req.Disabled {
			if target.ID == actorID(r) {
				writeError(w, http.StatusBadRequest, codeInvalidArgument, "不能禁用自己")
				return
			}
			if target.Role == roleAdmin {
				if err := a.ensureNotLastAdmin(r, target.ID, "不能禁用最后一个管理员"); err != nil {
					a.writeStoreError(w, r, err)
					return
				}
			}
		}
		upd.Disabled = req.Disabled
	}
	if req.Password != nil {
		if err := validatePassword(*req.Password, "密码"); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		hash, herr := auth.HashPassword(*req.Password)
		if herr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "密码不合法: "+herr.Error())
			return
		}
		upd.PasswordHash = &hash
	}
	updated, err := a.st.UpdateUser(r.Context(), target.ID, upd, a.nowMS())
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	if req.Password != nil {
		// 管理员重置密码后同时解除锁定，避免「密码换了还被锁着」。
		if err := a.st.ResetLoginState(r.Context(), target.ID, a.nowMS()); err != nil {
			a.logger.Warn("重置密码后清理登录锁定失败", "user_id", target.ID, "err", err)
		}
		a.login.resetUnknown(updated.Username)
		updated.FailedAttempts = 0
		updated.LockedUntil = 0
	}
	a.logger.Info("更新用户", "user_id", updated.ID, "role", updated.Role, "disabled", updated.Disabled)
	roleNames := a.roleDisplayNames(r.Context(), []string{updated.Role})
	writeData(w, http.StatusOK, userPayload{
		ID: updated.ID, Username: updated.Username, Role: updated.Role, RoleName: roleNames[updated.Role],
		DisplayName: updated.DisplayName, Phone: updated.Phone, Notes: updated.Notes,
		Disabled: updated.Disabled, CreatedAt: updated.CreatedAt,
		Locked:         updated.LockedUntil > a.nowMS(),
		LockedUntil:    updated.LockedUntil,
		FailedAttempts: updated.FailedAttempts,
	})
}

// handleUnlockUser 处理 POST /api/v1/users/{id}/unlock（user.manage，契约 §54）。
func (a *API) handleUnlockUser(w http.ResponseWriter, r *http.Request) {
	target, err := a.loadUser(w, r)
	if err != nil {
		return
	}
	if err := a.st.UnlockUser(r.Context(), target.ID, a.nowMS()); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.login.resetUnknown(target.Username)
	a.auditManual(r, "user.unlock", "user", target.ID, fmt.Sprintf(`{"username":%q}`, target.Username))
	a.logger.Info("解锁用户", "user_id", target.ID, "username", target.Username)
	writeData(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDeleteUser 处理 DELETE /api/v1/users/{id}（admin）。
//
// 禁止自删、禁止删除最后一个 admin。
func (a *API) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	target, err := a.loadUser(w, r)
	if err != nil {
		return
	}
	if target.ID == actorID(r) {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "不能删除自己的账号")
		return
	}
	if target.Username == "admin" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "内置超级管理员 admin 不能删除")
		return
	}
	if target.Role == roleAdmin {
		if err := a.ensureNotLastAdmin(r, target.ID, "不能删除最后一个管理员"); err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	}
	if err := a.st.DeleteUser(r.Context(), target.ID); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("删除用户", "user_id", target.ID, "username", target.Username)
	writeData(w, http.StatusOK, map[string]any{"id": target.ID})
}

// handleChangeOwnPassword 处理 POST /api/v1/users/me/password（所有角色）。
func (a *API) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.OldPassword == "" || req.NewPassword == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "old_password 与 new_password 不能为空")
		return
	}
	if err := validatePassword(req.NewPassword, "新密码"); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	if req.OldPassword == req.NewPassword {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "新密码不能与旧密码相同")
		return
	}
	record, err := a.st.GetUserRecord(r.Context(), actorID(r))
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	if !auth.VerifyPassword(record.PasswordHash, req.OldPassword) {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "旧密码错误")
		return
	}
	hash, herr := auth.HashPassword(req.NewPassword)
	if herr != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "新密码不合法: "+herr.Error())
		return
	}
	if _, err := a.st.UpdateUser(r.Context(), record.ID, store.UserUpdate{PasswordHash: &hash}, a.nowMS()); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("用户修改密码", "user_id", record.ID)
	writeData(w, http.StatusOK, map[string]any{"ok": true})
}

// loadUser 读取路径上的用户。
func (a *API) loadUser(w http.ResponseWriter, r *http.Request) (*store.UserRecord, error) {
	id := chi.URLParam(r, "userID")
	if id == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少用户 ID")
		return nil, errors.New("缺少用户 ID")
	}
	record, err := a.st.GetUserRecord(r.Context(), id)
	if err != nil {
		a.writeStoreError(w, r, err)
		return nil, err
	}
	return record, nil
}

// ensureNotLastAdmin 确认删除/降级该用户后仍有可用管理员。
func (a *API) ensureNotLastAdmin(r *http.Request, targetID, message string) error {
	admins, err := a.st.CountActiveAdmins(r.Context())
	if err != nil {
		return err
	}
	return ensureAdminRemains(admins, message)
}

// validatePassword 校验密码长度。
//
// 按**字符**（rune）而不是字节计：minPasswordRunes 与提示文案「N 个字符」保持一致，
// 否则「密码至少 8 个字符」对多字节字符（中文等）实际只要求 3 个。
func validatePassword(password, label string) error {
	if n := utf8.RuneCountInString(password); n < minPasswordRunes {
		return fmt.Errorf("%s长度不能少于 %d 个字符", label, minPasswordRunes)
	}
	return nil
}

// ensureAdminRemains 是纯逻辑判断（便于单测）。
func ensureAdminRemains(activeAdmins int, message string) error {
	if activeAdmins <= 1 {
		return fmt.Errorf("%s: %w", message, store.ErrConflict)
	}
	return nil
}

// handlePatchOwnProfile 处理 PATCH /api/v1/users/me（所有登录用户）：
// 只允许修改自己的姓名 / 电话 / 备注，不能改角色、密码或用户名。
func (a *API) handlePatchOwnProfile(w http.ResponseWriter, r *http.Request) {
	actor, ok := actorFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "缺少有效的登录凭证")
		return
	}
	var req struct {
		DisplayName *string `json:"display_name"`
		Phone       *string `json:"phone"`
		Notes       *string `json:"notes"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.DisplayName == nil && req.Phone == nil && req.Notes == nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"至少需要提供 display_name/phone/notes 之一")
		return
	}
	upd := store.UserUpdate{}
	if req.DisplayName != nil {
		v := strings.TrimSpace(*req.DisplayName)
		if err := validateText("display_name", v, maxDisplayNameRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.DisplayName = &v
	}
	if req.Phone != nil {
		v := strings.TrimSpace(*req.Phone)
		if err := validateText("phone", v, maxPhoneRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.Phone = &v
	}
	if req.Notes != nil {
		v := strings.TrimSpace(*req.Notes)
		if err := validateText("notes", v, maxUserNotesRunes, false); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		upd.Notes = &v
	}
	updated, err := a.st.UpdateUser(r.Context(), actor.ID, upd, a.nowMS())
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("更新个人资料", "user_id", updated.ID, "username", updated.Username)
	roleNames := a.roleDisplayNames(r.Context(), []string{updated.Role})
	writeData(w, http.StatusOK, userPayload{
		ID: updated.ID, Username: updated.Username, Role: updated.Role, RoleName: roleNames[updated.Role],
		DisplayName: updated.DisplayName, Phone: updated.Phone, Notes: updated.Notes,
		CreatedAt: updated.CreatedAt,
	})
}
