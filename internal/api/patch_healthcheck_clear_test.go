package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// TestPatchAppHealthcheckClearThreeState 覆盖 IDE-7：PATCH 的三态语义。
//
// 缺键 = 不修改；显式 null = 清空（库中为 NULL，不是空串也不是 0）；有值 = 设值。
// 同时保留历史契约「0 = 清除」。
func TestPatchAppHealthcheckClearThreeState(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	app := env.createAppVia(admin, "hc-clear", "hc-clear")
	appPath := "/api/v1/apps/" + app.ID

	patch := func(body map[string]any) appPayload {
		t.Helper()
		status, raw := env.request(http.MethodPatch, appPath, admin, body)
		if status != http.StatusOK {
			t.Fatalf("PATCH %v 失败: %d body=%s", body, status, raw)
		}
		var out struct {
			Data appPayload `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("解析 PATCH 响应失败: %v", err)
		}
		return out.Data
	}
	stored := func() *store.App {
		t.Helper()
		row, err := env.st.GetApp(context.Background(), app.ID)
		if err != nil {
			t.Fatalf("直接读库失败: %v", err)
		}
		return row
	}

	// 准备：路径 + 端口都已配置。
	got := patch(map[string]any{"healthcheck_path": hcPath, "healthcheck_port": 18080})
	if got.HealthcheckPath == nil || *got.HealthcheckPath != hcPath {
		t.Fatalf("前置条件失败：路径未写入 %v", got.HealthcheckPath)
	}
	if got.HealthcheckPort == nil || *got.HealthcheckPort != 18080 {
		t.Fatalf("前置条件失败：端口未写入 %v", got.HealthcheckPort)
	}

	// ① 缺键 = 不修改（只改名称，不能顺手清空健康检查）。
	got = patch(map[string]any{"name": "hc-clear-renamed"})
	if got.HealthcheckPath == nil || *got.HealthcheckPath != hcPath {
		t.Fatalf("缺键时健康检查路径不应被清空: %v", got.HealthcheckPath)
	}
	if got.HealthcheckPort == nil || *got.HealthcheckPort != 18080 {
		t.Fatalf("缺键时健康检查端口不应被清空: %v", got.HealthcheckPort)
	}

	// ② 只清路径（显式 null）：路径落 NULL，端口不变。
	got = patch(map[string]any{"healthcheck_path": nil})
	if got.HealthcheckPath != nil {
		t.Fatalf("显式 null 应清空 healthcheck_path: %v", *got.HealthcheckPath)
	}
	if got.HealthcheckPort == nil || *got.HealthcheckPort != 18080 {
		t.Fatalf("只清路径时端口不应变: %v", got.HealthcheckPort)
	}
	if row := stored(); row.HealthcheckPath != nil {
		t.Fatalf("库中 healthcheck_path 应为 NULL，实际 %q", *row.HealthcheckPath)
	}

	// ③ 只清端口（显式 null）：端口落 NULL，不是 0；路径不受影响。
	got = patch(map[string]any{"healthcheck_path": "/healthz", "healthcheck_port": 18081})
	if got.HealthcheckPort == nil || *got.HealthcheckPort != 18081 {
		t.Fatalf("前置条件失败：端口未更新 %v", got.HealthcheckPort)
	}
	got = patch(map[string]any{"healthcheck_port": nil})
	if got.HealthcheckPort != nil {
		t.Fatalf("显式 null 应清空 healthcheck_port（不能读回 0）: %v", *got.HealthcheckPort)
	}
	if got.HealthcheckPath == nil || *got.HealthcheckPath != "/healthz" {
		t.Fatalf("只清端口时路径不应变: %v", got.HealthcheckPath)
	}
	if row := stored(); row.HealthcheckPort != nil {
		t.Fatalf("库中 healthcheck_port 应为 NULL，实际 %d", *row.HealthcheckPort)
	}

	// ④ 两者同时清空（同一次请求）。
	got = patch(map[string]any{
		"healthcheck_path": "/readyz", "healthcheck_port": 18082,
	})
	if got.HealthcheckPath == nil || got.HealthcheckPort == nil {
		t.Fatalf("前置条件失败：健康检查未配置 %+v", got)
	}
	got = patch(map[string]any{"healthcheck_path": nil, "healthcheck_port": nil})
	if got.HealthcheckPath != nil || got.HealthcheckPort != nil {
		t.Fatalf("同时清空应都为 null: path=%v port=%v", got.HealthcheckPath, got.HealthcheckPort)
	}
	if row := stored(); row.HealthcheckPath != nil || row.HealthcheckPort != nil {
		t.Fatalf("库中两项都应为 NULL: path=%v port=%v", row.HealthcheckPath, row.HealthcheckPort)
	}

	// ⑤ 空串等同于清空（兼容旧客户端/直接调 API 的调用方）。
	got = patch(map[string]any{"healthcheck_path": "/livez", "healthcheck_port": 18083})
	if got.HealthcheckPath == nil || got.HealthcheckPort == nil {
		t.Fatalf("前置条件失败：健康检查未配置 %+v", got)
	}
	got = patch(map[string]any{"healthcheck_path": "", "healthcheck_port": 0})
	if got.HealthcheckPath != nil || got.HealthcheckPort != nil {
		t.Fatalf("空串/0 应清空: path=%v port=%v", got.HealthcheckPath, got.HealthcheckPort)
	}
	if row := stored(); row.HealthcheckPath != nil || row.HealthcheckPort != nil {
		t.Fatalf("空串/0 清空后库中应为 NULL: path=%v port=%v", row.HealthcheckPath, row.HealthcheckPort)
	}

	// ⑥ 清空后再设值仍然可用（三态不是单向的）。
	got = patch(map[string]any{"healthcheck_path": "/healthz", "healthcheck_port": 18084})
	if got.HealthcheckPath == nil || *got.HealthcheckPath != "/healthz" {
		t.Fatalf("清空后应能重新设值: %v", got.HealthcheckPath)
	}
	if got.HealthcheckPort == nil || *got.HealthcheckPort != 18084 {
		t.Fatalf("清空后应能重新设值: %v", got.HealthcheckPort)
	}

	// ⑦ 清空本身也算「提供了字段」，不能报「至少需要提供」。
	status, raw := env.request(http.MethodPatch, appPath, admin, map[string]any{"healthcheck_path": nil})
	if status != http.StatusOK {
		t.Fatalf("只清空 healthcheck_path 应 200，实际 %d body=%s", status, raw)
	}
	// ⑧ 非法路径在清空语义下仍要 400（校验不能被三态绕过）。
	status, raw = env.request(http.MethodPatch, appPath, admin, map[string]any{"healthcheck_path": "healthz"})
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "必须以 / 开头") {
		t.Fatalf("非法路径应 400 并指名原因: %d body=%s", status, raw)
	}
}

// hcPath 是测试内复用的健康检查路径，避免多处写字符串。
const hcPath = "/healthz"

// TestHealthCheckSkippedAfterClear 覆盖 IDE-7 验收 5：清空后发布，日志写明「未配置 healthcheck_path」。
func TestHealthCheckSkippedAfterClear(t *testing.T) {
	pathValue := "/healthz"
	portValue := 18090
	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckPath = &pathValue
		app.HealthcheckPort = &portValue
	})
	admin := f.env.login()

	// 通过 HTTP 清空两项（模拟界面「留空即清除」）。
	status, raw := f.env.request(http.MethodPatch, "/api/v1/apps/"+f.app.ID, admin, map[string]any{
		"healthcheck_path": nil, "healthcheck_port": nil,
	})
	if status != http.StatusOK {
		t.Fatalf("清空健康检查失败: %d body=%s", status, raw)
	}

	f.orch.runRelease(context.Background(), f.rel.ID)
	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusSuccess {
		t.Fatalf("清空健康检查后发布应成功，实际 %s（%s）", run.Status, derefStr(run.Message))
	}
	logs := runLogText(t, f.env, f.runID)
	if !strings.Contains(logs, "跳过健康检查：未配置 healthcheck_path") {
		t.Fatalf("日志应写明跳过原因: %q", logs)
	}
}
