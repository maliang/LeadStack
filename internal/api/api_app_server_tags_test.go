package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// createAppWithTagsVia 通过 REST 创建带标签的应用（不传 tags 时复刻存量应用形状）。
func (e *testEnv) createAppWithTagsVia(jwt, name, slug string, tags []string) appPayload {
	e.t.Helper()
	body := map[string]any{"name": name, "slug": slug}
	if tags != nil {
		body["server_tags"] = tags
	}
	status, raw := e.request(http.MethodPost, "/api/v1/apps", jwt, body)
	if status != http.StatusCreated {
		e.t.Fatalf("创建应用失败: status=%d body=%s", status, raw)
	}
	var out struct {
		Data appPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatalf("解析应用失败: %v", err)
	}
	return out.Data
}

// TestAppServerTagsPayloadAndCRUD 覆盖 IDE-13 的读写契约：
// 创建/详情/列表都返回 server_tags，存量应用返回 [] 而不是 null 或字段缺失。
func TestAppServerTagsPayloadAndCRUD(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()

	// 创建：去首尾空白、去重、丢弃空项。
	app := env.createAppWithTagsVia(jwt, "标签应用", "tagged", []string{"web", " bj ", "web", ""})
	if strings.Join(app.ServerTags, ",") != "web,bj" {
		t.Fatalf("创建返回的 server_tags 未归一化: %+v", app.ServerTags)
	}

	// 详情
	status, raw := env.request(http.MethodGet, "/api/v1/apps/"+app.ID, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询应用详情失败: status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"server_tags":["web","bj"]`) {
		t.Fatalf("详情未返回 server_tags: %s", raw)
	}

	// 列表
	status, raw = env.request(http.MethodGet, "/api/v1/apps", jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询应用列表失败: status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"server_tags":["web","bj"]`) {
		t.Fatalf("列表未返回 server_tags: %s", raw)
	}

	// 存量应用（不传 server_tags）：字段必须存在且为 []，不是 null/缺失。
	legacy := env.createAppWithTagsVia(jwt, "存量应用", "legacy-app", nil)
	if legacy.ServerTags == nil || len(legacy.ServerTags) != 0 {
		t.Fatalf("存量应用的 server_tags 应为空数组，实际 %+v", legacy.ServerTags)
	}
	status, raw = env.request(http.MethodGet, "/api/v1/apps/"+legacy.ID, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询存量应用失败: status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"server_tags":[]`) {
		t.Fatalf("存量应用应返回 \"server_tags\":[]: %s", raw)
	}
	if strings.Contains(string(raw), `"server_tags":null`) {
		t.Fatalf("存量应用不应返回 null: %s", raw)
	}

	// PATCH：整体覆盖
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, jwt,
		map[string]any{"server_tags": []string{"db"}})
	if status != http.StatusOK {
		t.Fatalf("更新标签失败: status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"server_tags":["db"]`) {
		t.Fatalf("PATCH 未覆盖标签: %s", raw)
	}

	// PATCH：[] = 清空绑定（退回全量发布范围）
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, jwt,
		map[string]any{"server_tags": []string{}})
	if status != http.StatusOK {
		t.Fatalf("清空标签失败: status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"server_tags":[]`) {
		t.Fatalf("清空后应为空数组: %s", raw)
	}

	// 标签校验：数量上限、单标签长度、控制字符
	tooMany := make([]string, 0, maxAppServerTagCount+1)
	for i := 0; i < maxAppServerTagCount+1; i++ {
		tooMany = append(tooMany, "t"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, jwt,
		map[string]any{"server_tags": tooMany})
	if status != http.StatusBadRequest {
		t.Fatalf("超出数量上限期望 400，实际 %d（body=%s）", status, raw)
	}
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, jwt,
		map[string]any{"server_tags": []string{strings.Repeat("x", maxAppServerTagRunes+1)}})
	if status != http.StatusBadRequest {
		t.Fatalf("标签超长期望 400，实际 %d（body=%s）", status, raw)
	}
	status, raw = env.request(http.MethodPost, "/api/v1/apps", jwt,
		map[string]any{"name": "控制字符", "slug": "ctrl", "server_tags": []string{"we\nb"}})
	if status != http.StatusBadRequest {
		t.Fatalf("控制字符期望 400，实际 %d（body=%s）", status, raw)
	}
}

// TestReleaseTargetMustMatchAppServerTags 覆盖发布创建的服务端校验：
// 应用绑定标签时越界目标 400 且点名服务器；未绑定标签时行为完全不变。
func TestReleaseTargetMustMatchAppServerTags(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()
	tmpl := env.createTemplateVia(jwt, "binary 部署", "binary", "mkdir -p {{RELEASE_DIR}}")
	webSrv := env.createServerVia(jwt, map[string]any{
		"name": "web-01", "host": "10.60.0.1", "mode": "agent", "tags": []string{"web", "bj"},
	})
	dbSrv := env.createServerVia(jwt, map[string]any{
		"name": "db-01", "host": "10.60.0.2", "mode": "agent", "tags": []string{"db"},
	})
	plainSrv := env.createServerVia(jwt, map[string]any{
		"name": "plain-01", "host": "10.60.0.3", "mode": "agent",
	})

	app := env.createAppWithTagsVia(jwt, "绑定 web", "web-app", []string{"web"})

	// 命中：只提交持 web 标签的服务器 → 201
	status, raw := env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
		"app_id": app.ID, "template_id": tmpl.ID, "version": "1.0.0", "server_ids": []string{webSrv.ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("命中标签的发布应成功: status=%d body=%s", status, raw)
	}

	// 越界：目标含无 web 标签的服务器 → 400，报文点名不匹配的服务器
	status, raw = env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
		"app_id": app.ID, "template_id": tmpl.ID, "version": "1.0.1",
		"server_ids": []string{webSrv.ID, dbSrv.ID, plainSrv.ID},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("越界目标期望 400，实际 %d（body=%s）", status, raw)
	}
	msg := string(raw)
	if !strings.Contains(msg, dbSrv.Name) || !strings.Contains(msg, plainSrv.Name) {
		t.Fatalf("400 报文应点名不匹配的服务器（%s/%s）: %s", dbSrv.Name, plainSrv.Name, msg)
	}
	if strings.Contains(msg, webSrv.Name) {
		t.Fatalf("400 报文不应包含匹配的服务器 %s: %s", webSrv.Name, msg)
	}
	// 越界请求不得落库
	releases, err := env.st.ListReleases(t.Context(), store.ReleaseFilter{AppID: app.ID})
	if err != nil {
		t.Fatalf("查询发布列表失败: %v", err)
	}
	if len(releases) != 1 {
		t.Fatalf("越界请求不应创建发布，实际 %d 条", len(releases))
	}

	// 零回归：未绑定标签的应用，目标照旧全量可选
	openApp := env.createAppWithTagsVia(jwt, "未绑定", "open-app", nil)
	status, raw = env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
		"app_id": openApp.ID, "template_id": tmpl.ID, "version": "1.0.0",
		"server_ids": []string{webSrv.ID, dbSrv.ID, plainSrv.ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("未绑定标签的应用应保持全量可选: status=%d body=%s", status, raw)
	}

	// 解除绑定后，原应用也恢复全量可选
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+app.ID, jwt,
		map[string]any{"server_tags": []string{}})
	if status != http.StatusOK {
		t.Fatalf("清空应用标签失败: status=%d body=%s", status, raw)
	}
	status, raw = env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
		"app_id": app.ID, "template_id": tmpl.ID, "version": "1.0.2",
		"server_ids": []string{dbSrv.ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("清空标签后应恢复全量可选: status=%d body=%s", status, raw)
	}
}

// TestRetryAndRollbackReuseAppTagJudgment 覆盖「创建/重试/回滚共用同一判定」：
// 显式指定越界目标时，重试与回滚同样返回 400 并点名服务器；不指定目标时不额外拦截。
func TestRetryAndRollbackReuseAppTagJudgment(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()
	tmpl := env.createTemplateVia(jwt, "binary 部署", "binary", "mkdir -p {{RELEASE_DIR}}")
	webSrv := env.createServerVia(jwt, map[string]any{
		"name": "retry-web", "host": "10.61.0.1", "mode": "agent", "tags": []string{"web"},
	})
	dbSrv := env.createServerVia(jwt, map[string]any{
		"name": "retry-db", "host": "10.61.0.2", "mode": "agent", "tags": []string{"db"},
	})
	app := env.createAppWithTagsVia(jwt, "重试应用", "retry-app", []string{"web"})

	status, raw := env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
		"app_id": app.ID, "template_id": tmpl.ID, "version": "2.0.0", "server_ids": []string{webSrv.ID},
	})
	if status != http.StatusCreated {
		t.Fatalf("创建发布失败: status=%d body=%s", status, raw)
	}
	var created struct {
		Data createReleaseResponse `json:"data"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("解析发布响应失败: %v", err)
	}
	releaseID := created.Data.Release.ID

	// 重试：显式指定无 web 标签的服务器 → 400
	status, raw = env.request(http.MethodPost, "/api/v1/releases/"+releaseID+"/retry", jwt,
		map[string]any{"server_ids": []string{dbSrv.ID}})
	if status != http.StatusBadRequest {
		t.Fatalf("重试越界目标期望 400，实际 %d（body=%s）", status, raw)
	}
	if !strings.Contains(string(raw), dbSrv.Name) {
		t.Fatalf("重试 400 报文应点名 %s: %s", dbSrv.Name, raw)
	}
	if len(env.deploy.retried) != 0 {
		t.Fatalf("越界重试不应到达编排器，实际调用 %+v", env.deploy.retried)
	}

	// 重试：不指定目标 → 不额外拦截（沿用发布单原目标）
	status, raw = env.request(http.MethodPost, "/api/v1/releases/"+releaseID+"/retry", jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("不指定目标的重试应放行: status=%d body=%s", status, raw)
	}

	// 回滚：显式指定越界目标 → 400
	status, raw = env.request(http.MethodPost, "/api/v1/releases/"+releaseID+"/rollback", jwt,
		map[string]any{"server_ids": []string{dbSrv.ID}})
	if status != http.StatusBadRequest {
		t.Fatalf("回滚越界目标期望 400，实际 %d（body=%s）", status, raw)
	}
	if len(env.deploy.rolledBack) != 0 {
		t.Fatalf("越界回滚不应到达编排器，实际调用 %+v", env.deploy.rolledBack)
	}
	// 回滚：显式指定命中目标 → 放行
	status, raw = env.request(http.MethodPost, "/api/v1/releases/"+releaseID+"/rollback", jwt,
		map[string]any{"server_ids": []string{webSrv.ID}})
	if status != http.StatusOK {
		t.Fatalf("命中标签的回滚应放行: status=%d body=%s", status, raw)
	}
}
