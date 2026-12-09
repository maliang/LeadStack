package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// TestPatchAppHealthcheckProbe 覆盖 IDE-8 的 API 契约：探测位置字段三态读写、
// 自定义主机校验、以及 healthcheck_target 只读计算字段。
func TestPatchAppHealthcheckProbe(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	app := env.createAppVia(admin, "hc-probe", "hc-probe")
	appPath := "/api/v1/apps/" + app.ID

	patchRaw := func(body map[string]any) (int, []byte) {
		t.Helper()
		return env.request(http.MethodPatch, appPath, admin, body)
	}
	patch := func(body map[string]any) appPayload {
		t.Helper()
		status, raw := patchRaw(body)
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
	assertTarget := func(got appPayload, wantProbe, wantHost, wantURL string, wantPort int) {
		t.Helper()
		if got.HealthcheckProbe != wantProbe {
			t.Fatalf("healthcheck_probe = %q，期望 %q", got.HealthcheckProbe, wantProbe)
		}
		if got.HealthcheckTarget == nil {
			t.Fatal("响应必须带 healthcheck_target")
		}
		tg := got.HealthcheckTarget
		if tg.Probe != wantProbe {
			t.Fatalf("healthcheck_target.probe = %q，期望 %q", tg.Probe, wantProbe)
		}
		if tg.Host != wantHost {
			t.Fatalf("healthcheck_target.host = %q，期望 %q", tg.Host, wantHost)
		}
		if wantPort != 0 && tg.Port != wantPort {
			t.Fatalf("healthcheck_target.port = %d，期望 %d", tg.Port, wantPort)
		}
		if tg.URL != wantURL {
			t.Fatalf("healthcheck_target.url = %q，期望 %q", tg.URL, wantURL)
		}
	}

	// ① 默认：旧数据行为不变（server），未发布过 → host/url 为空但有字段。
	assertTarget(app, store.HealthProbeServer, "", "", 0)

	// ② 选本机回环 → 生效地址是 127.0.0.1（界面直接用这个 url）。
	got := patch(map[string]any{
		"healthcheck_probe": "loopback", "healthcheck_path": "/healthz", "healthcheck_port": 8080,
	})
	assertTarget(got, store.HealthProbeLoopback, "127.0.0.1", "http://127.0.0.1:8080/healthz", 8080)
	if row := stored(); row.HealthcheckProbe != store.HealthProbeLoopback {
		t.Fatalf("库中 healthcheck_probe = %q，期望 loopback", row.HealthcheckProbe)
	}

	// ③ 只改名称：探测位置不能被顺手改掉。
	got = patch(map[string]any{"name": "hc-probe-renamed"})
	assertTarget(got, store.HealthProbeLoopback, "127.0.0.1", "http://127.0.0.1:8080/healthz", 8080)

	// ④ 端口回退：清掉 healthcheck_port 后自动用 site_port。
	got = patch(map[string]any{"healthcheck_port": nil, "site_port": 3000})
	assertTarget(got, store.HealthProbeLoopback, "127.0.0.1", "http://127.0.0.1:3000/healthz", 3000)
	// 清掉 site_port 后两者都空 → url 为空（跳过探测）；site_port 用 0 表达清除。
	got = patch(map[string]any{"site_port": 0})
	if got.HealthcheckTarget.URL != "" {
		t.Fatalf("端口都为空时 url 应为空，实际 %q", got.HealthcheckTarget.URL)
	}
	got = patch(map[string]any{"healthcheck_port": 8080})

	// ⑤ 选自定义但没填主机 → 400 且说明缺什么。
	status, raw := patchRaw(map[string]any{"healthcheck_probe": "custom"})
	if status != http.StatusBadRequest {
		t.Fatalf("自定义缺主机应 400，实际 %d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), "healthcheck_probe_host") {
		t.Fatalf("400 文案应指出要填的字段: %s", raw)
	}

	// ⑥ 非法主机：协议 / 端口 / 路径各自给出具体原因（不是笼统的「保存失败」）。
	for host, want := range map[string]string{
		"http://10.1.2.3": "协议",
		"10.1.2.3:8080":   "端口",
		"10.1.2.3/x":      "路径",
	} {
		status, raw := patchRaw(map[string]any{"healthcheck_probe": "custom", "healthcheck_probe_host": host})
		if status != http.StatusBadRequest {
			t.Fatalf("%q 应 400，实际 %d body=%s", host, status, raw)
		}
		if !strings.Contains(string(raw), want) {
			t.Fatalf("%q 的报错应包含 %q: %s", host, want, raw)
		}
	}

	// ⑦ 合法自定义主机 → 生效地址用它。
	got = patch(map[string]any{"healthcheck_probe": "custom", "healthcheck_probe_host": "10.1.2.3"})
	assertTarget(got, store.HealthProbeCustom, "10.1.2.3", "http://10.1.2.3:8080/healthz", 8080)
	if row := stored(); row.HealthcheckProbeHost == nil || *row.HealthcheckProbeHost != "10.1.2.3" {
		t.Fatalf("库中 healthcheck_probe_host 未写入: %v", row.HealthcheckProbeHost)
	}

	// ⑧ 非法探测位置 → 400 并列出可选值。
	status, raw = patchRaw(map[string]any{"healthcheck_probe": "target"})
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "custom") {
		t.Fatalf("非法探测位置应 400 并列出可选值: %d body=%s", status, raw)
	}

	// ⑨ 显式 null = 清空 → 回到默认 server（主机保留但被忽略）。
	got = patch(map[string]any{"healthcheck_probe": nil})
	assertTarget(got, store.HealthProbeServer, "", "", 0)
	if row := stored(); row.HealthcheckProbe != store.HealthProbeServer {
		t.Fatalf("清空后库中应为 server，实际 %q", row.HealthcheckProbe)
	}

	// ⑩ 显式 null 清主机 → 落 NULL。
	got = patch(map[string]any{"healthcheck_probe_host": nil})
	if got.HealthcheckProbeHost != nil {
		t.Fatalf("清空后 healthcheck_probe_host 应为 null: %v", *got.HealthcheckProbeHost)
	}
	if row := stored(); row.HealthcheckProbeHost != nil {
		t.Fatalf("库中 healthcheck_probe_host 应为 NULL，实际 %q", *row.HealthcheckProbeHost)
	}

	// ⑪ custom 状态下单独清空主机 → 400（合并后仍是 custom 且没主机）。
	patch(map[string]any{"healthcheck_probe": "custom", "healthcheck_probe_host": "10.1.2.3"})
	status, raw = patchRaw(map[string]any{"healthcheck_probe_host": nil})
	if status != http.StatusBadRequest {
		t.Fatalf("custom 下清空主机应被拒绝，实际 %d body=%s", status, raw)
	}

	// ⑫ 改回 server 并持久化（验收 4）。
	got = patch(map[string]any{"healthcheck_probe": "server"})
	assertTarget(got, store.HealthProbeServer, "", "", 0)
	if row := stored(); row.HealthcheckProbe != store.HealthProbeServer {
		t.Fatalf("改回 server 未持久化: %q", row.HealthcheckProbe)
	}
}

// TestCreateAppHealthcheckProbe 覆盖创建接口：探测位置同样可写，非法值/缺主机照样拒绝。
func TestCreateAppHealthcheckProbe(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()

	// 合法：直接建 loopback 应用。
	status, raw := env.request(http.MethodPost, "/api/v1/apps", admin, map[string]any{
		"name": "回环应用", "slug": "probe-create", "healthcheck_probe": "loopback",
		"healthcheck_path": "/healthz", "healthcheck_port": 8080,
	})
	if status != http.StatusCreated {
		t.Fatalf("创建应用失败: %d body=%s", status, raw)
	}
	var out struct {
		Data appPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析创建响应失败: %v", err)
	}
	if out.Data.HealthcheckProbe != store.HealthProbeLoopback {
		t.Fatalf("创建时探测位置未写入: %q", out.Data.HealthcheckProbe)
	}
	if out.Data.HealthcheckTarget == nil || out.Data.HealthcheckTarget.URL != "http://127.0.0.1:8080/healthz" {
		t.Fatalf("创建响应应带生效地址: %+v", out.Data.HealthcheckTarget)
	}

	// 非法：custom 缺主机。
	status, raw = env.request(http.MethodPost, "/api/v1/apps", admin, map[string]any{
		"name": "自定义应用", "slug": "probe-create-bad", "healthcheck_probe": "custom",
	})
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "healthcheck_probe_host") {
		t.Fatalf("custom 缺主机应 400: %d body=%s", status, raw)
	}
}

// TestGetAppHealthcheckTargetFromLatestRelease 覆盖 server 模式的生效地址来源：
// 应用不绑定服务器，目标主机取自**最近一次发布**的目标服务器。
func TestGetAppHealthcheckTargetFromLatestRelease(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	ctx := context.Background()

	srv := &store.Server{ID: "srv-target", Name: "target", Host: "203.0.113.50", Port: 22,
		Mode: store.ModeSSH, Status: "online", CreatedAt: store.NowMS()}
	if err := env.st.CreateServer(ctx, srv); err != nil {
		t.Fatalf("创建服务器失败: %v", err)
	}
	app := env.createAppVia(admin, "hc-target", "hc-target")
	if status, raw := env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, admin, map[string]any{
		"healthcheck_path": "/healthz", "healthcheck_port": 8080,
	}); status != http.StatusOK {
		t.Fatalf("写入健康检查失败: %d body=%s", status, raw)
	}
	rel := &store.Release{ID: "rel-target", AppID: app.ID, TemplateID: "tpl", Version: "1.0.0",
		TemplateSnapshot: "{}", Status: store.ReleaseStatusSuccess, CreatedAt: store.NowMS(), Concurrency: 1}
	if err := env.st.CreateRelease(ctx, rel, []store.ReleaseRun{
		{ID: "run-target", ReleaseID: rel.ID, ServerID: srv.ID, Status: store.ReleaseStatusSuccess},
	}); err != nil {
		t.Fatalf("创建发布失败: %v", err)
	}

	status, raw := env.request(http.MethodGet, "/api/v1/apps/"+app.ID, admin, nil)
	if status != http.StatusOK {
		t.Fatalf("读取应用失败: %d body=%s", status, raw)
	}
	var out struct {
		Data appPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析应用失败: %v", err)
	}
	tg := out.Data.HealthcheckTarget
	if tg == nil {
		t.Fatal("详情必须带 healthcheck_target")
	}
	if tg.Probe != store.HealthProbeServer || tg.Host != "203.0.113.50" ||
		tg.URL != "http://203.0.113.50:8080/healthz" {
		t.Fatalf("server 模式生效地址不符: %+v", tg)
	}
	if tg.OnTarget {
		t.Fatalf("server 模式由控制端直连，on_target 应为 false: %+v", tg)
	}
}
