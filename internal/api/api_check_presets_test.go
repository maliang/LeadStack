package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/checker"
)

// presetListBody 是 GET /checks/presets 的响应形状。
type presetListBody struct {
	Data []checkPreset `json:"data"`
}

// presetExec 是 process 检测的假执行通道：目标机「有 1 个匹配进程」。
type presetExec struct{ calls int }

func (e *presetExec) Exec(_ context.Context, _, command string, _ int) (string, string, int, error) {
	e.calls++
	if !strings.Contains(command, "ps ") {
		return "", "unexpected command", 1, nil
	}
	return "1\n", "", 0, nil
}

// fetchCheckPresets 取预设清单。
func fetchCheckPresets(t *testing.T, env *testEnv, jwt string) []checkPreset {
	t.Helper()
	status, raw := env.request(http.MethodGet, "/api/v1/checks/presets", jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("读取检测项预设失败: status=%d body=%s", status, raw)
	}
	var body presetListBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("解析预设响应失败: %v body=%s", err, raw)
	}
	return body.Data
}

// presetItem 在预设里按 (key, kind, target) 找一条；target 为空时按 kind 找第一条。
func presetItem(t *testing.T, presets []checkPreset, key, kind, target string) checkPresetItem {
	t.Helper()
	for _, p := range presets {
		if p.Key != key {
			continue
		}
		for _, item := range p.Checks {
			if item.Kind == kind && (target == "" || item.Target == target) {
				return item
			}
		}
	}
	t.Fatalf("预设 %s 里没有 kind=%s target=%s 的检测项", key, kind, target)
	return checkPresetItem{}
}

// TestCheckPresetsContractEnumerated 锁定预设清单这一契约面：
// 可枚举（4 个预设）、每条的 kind/target/params 都能被现有写接口的校验接受、
// tcp 类不写死主机地址、自定义应用要求用户填 target。
func TestCheckPresetsContractEnumerated(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()

	presets := fetchCheckPresets(t, env, admin)
	if len(presets) != 4 {
		t.Fatalf("预设应为 4 个，实际 %d: %+v", len(presets), presets)
	}
	seen := map[string]bool{}
	for _, p := range presets {
		if p.Key == "" || p.Name == "" {
			t.Fatalf("预设缺少 key/name: %+v", p)
		}
		if seen[p.Key] {
			t.Fatalf("预设 key 重复: %s", p.Key)
		}
		seen[p.Key] = true
		if len(p.Checks) == 0 {
			t.Fatalf("预设 %s 没有检测项", p.Key)
		}
		for _, item := range p.Checks {
			if _, ok := checkKinds[item.Kind]; !ok {
				t.Fatalf("预设 %s 的 kind=%q 不在检测类型白名单内", p.Key, item.Kind)
			}
			if _, err := normalizeTimeoutS(item.TimeoutS); err != nil {
				t.Fatalf("预设 %s 的 timeout_s 不合法: %v", p.Key, err)
			}
			params, err := normalizeCheckParams(item.Kind, item.Params)
			if err != nil {
				t.Fatalf("预设 %s 的 params 不被现有校验接受: %v", p.Key, err)
			}
			if want, _ := json.Marshal(params); string(want) != mustJSON(t, item.Params) {
				t.Fatalf("预设 %s 的 params 未按现有口径归一: got=%s want=%s",
					p.Key, mustJSON(t, item.Params), want)
			}

			switch {
			case item.TargetFromServer:
				// tcp 类不写死主机地址：target 必须为空，只给端口。
				if item.Kind != "tcp" || item.Target != "" || item.Port < 1 || item.Port > 65535 {
					t.Fatalf("预设 %s 的 target_from_server 项应为「空 target + 1-65535 端口」: %+v", p.Key, item)
				}
				if err := validateCheckTarget(item.Kind, fmt.Sprintf("127.0.0.1:%d", item.Port)); err != nil {
					t.Fatalf("预设 %s 的端口 %d 拼成 target 后不被接受: %v", p.Key, item.Port, err)
				}
			case item.RequiresTarget:
				if item.Target != "" {
					t.Fatalf("预设 %s 的 requires_target 项不应预填 target: %+v", p.Key, item)
				}
			default:
				if err := validateCheckTarget(item.Kind, item.Target); err != nil {
					t.Fatalf("预设 %s 的 target 不被接受: %v", p.Key, err)
				}
			}

			if item.Optional && item.Target == "" && !item.TargetFromServer {
				t.Fatalf("预设 %s 的可选项既没有 target 也不取服务器地址: %+v", p.Key, item)
			}
			for _, alt := range item.Alternatives {
				if err := validateCheckTarget(item.Kind, alt); err != nil {
					t.Fatalf("预设 %s 的备选 target %q 不被接受: %v", p.Key, alt, err)
				}
			}
		}
	}

	// 三个服务预设都必须带上「必选进程检测项」，且进程名按约定。
	for _, want := range []struct{ key, target string }{
		{"nginx", "nginx"}, {"mysql", "mysqld"}, {"redis", "redis-server"},
	} {
		item := presetItem(t, presets, want.key, "process", want.target)
		if item.Optional {
			t.Fatalf("预设 %s 的 %s 进程检测不应是可选", want.key, want.target)
		}
	}
	// nginx 的 80/443 端口是可选 tcp。
	for _, port := range []int{80, 443} {
		found := false
		for _, item := range presetItem4Key(t, presets, "nginx").Checks {
			if item.Kind == "tcp" && item.Port == port && item.Optional && item.TargetFromServer {
				found = true
			}
		}
		if !found {
			t.Fatalf("nginx 预设缺少可选端口 %d", port)
		}
	}
	// 自定义应用：必须由用户填进程名。
	if item := presetItem(t, presets, "custom-app", "process", ""); !item.RequiresTarget {
		t.Fatalf("自定义应用预设应要求填写进程名: %+v", item)
	}
}

// presetItem4Key 取单个预设。
func presetItem4Key(t *testing.T, presets []checkPreset, key string) checkPreset {
	t.Helper()
	for _, p := range presets {
		if p.Key == key {
			return p
		}
	}
	t.Fatalf("没有预设 %s", key)
	return checkPreset{}
}

// TestCheckPresetsAcceptedByChecker 证明预设默认值能被现有 checker 真实探测
// （不改 checker：只是把预设的 kind/target/params 原样交给 checker.Probe）。
func TestCheckPresetsAcceptedByChecker(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	presets := fetchCheckPresets(t, env, admin)

	exec := &presetExec{}
	probed := 0
	for _, p := range presets {
		for _, item := range p.Checks {
			if item.Kind != "process" || item.Target == "" {
				continue // 端口项与「待用户填进程名」项没有可探测的固定 target
			}
			res := checker.Probe(context.Background(), checker.Spec{
				Kind:      checker.Kind(item.Kind),
				Target:    item.Target,
				TimeoutS:  item.TimeoutS,
				Params:    item.Params,
				IntervalS: 30,
			}, exec, "srv-preset")
			if !res.OK {
				t.Fatalf("预设 %s 的进程 target=%q 未被 checker 接受: %s", p.Key, item.Target, res.Message)
			}
			probed++
		}
	}
	if probed != 3 {
		t.Fatalf("应有 3 个可探测的进程预设，实际 %d", probed)
	}
	if exec.calls != probed {
		t.Fatalf("执行通道调用次数应为 %d，实际 %d", probed, exec.calls)
	}
}

// TestCreateCheckFromPresetBindsSingleServer 覆盖验收 1：
// 在服务器 S 上用 nginx 预设提交（server_ids 单元素）→ 只绑定 S，其他服务器检测列表不变。
func TestCreateCheckFromPresetBindsSingleServer(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srvS := env.createServerVia(admin, map[string]any{"name": "preset-s", "host": "10.60.0.1", "mode": "agent"})
	srvOther := env.createServerVia(admin, map[string]any{"name": "preset-o", "host": "10.60.0.2", "mode": "agent"})

	other := env.createCheckVia(admin, map[string]any{
		"name": "其他机器的检测", "kind": "tcp", "target": "127.0.0.1:22",
		"interval_s": 30, "server_ids": []string{srvOther.ID},
	})

	presets := fetchCheckPresets(t, env, admin)
	item := presetItem(t, presets, "nginx", "process", "nginx")
	created := env.createCheckVia(admin, map[string]any{
		"name": "Nginx 进程", "kind": item.Kind, "target": item.Target,
		"interval_s": 30, "timeout_s": item.TimeoutS, "params": item.Params,
		"server_ids": []string{srvS.ID},
	})
	if created.TargetCount != 1 || created.ServerCount != 1 {
		t.Fatalf("预设提交应只绑定 1 台，实际 target_count=%d server_count=%d",
			created.TargetCount, created.ServerCount)
	}
	if len(created.ServerIDs) != 1 || created.ServerIDs[0] != srvS.ID {
		t.Fatalf("预设提交后 server_ids 应为 [%s]，实际 %v", srvS.ID, created.ServerIDs)
	}

	// S 的检测列表出现该检测项。
	status, raw := env.request(http.MethodGet, "/api/v1/servers/"+srvS.ID+"/checks", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("查询 S 的检测项失败: %d body=%s", status, raw)
	}
	var onS struct {
		Data []checkPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &onS); err != nil {
		t.Fatalf("解析 S 检测项失败: %v", err)
	}
	if len(onS.Data) != 1 || onS.Data[0].ID != created.ID {
		t.Fatalf("S 的检测列表应只有新建的那条，实际 %+v", onS.Data)
	}

	// 其他服务器的检测列表不变（仍只有它自己那条）。
	status, raw = env.request(http.MethodGet, "/api/v1/servers/"+srvOther.ID+"/checks", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("查询其他服务器检测项失败: %d body=%s", status, raw)
	}
	var onOther struct {
		Data []checkPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &onOther); err != nil {
		t.Fatalf("解析其他服务器检测项失败: %v", err)
	}
	if len(onOther.Data) != 1 || onOther.Data[0].ID != other.ID {
		t.Fatalf("其他服务器检测列表被改变: %+v", onOther.Data)
	}
}

// TestCheckPresetsPermissions 覆盖验收 2：
// 没有 check.write 的角色 → 写接口 403 且错误可读；读接口（预设、列表）仍可用。
// 没有 check.read 的角色 → 预设接口 403。
func TestCheckPresetsPermissions(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "preset-perm", "host": "10.61.0.1", "mode": "agent"})

	// viewer：有 check.read，没有 check.write。
	env.createUserVia(admin, "preset-viewer", "PresetView-123", "viewer")
	viewer := env.loginAs(t, "preset-viewer", "PresetView-123")

	presets := fetchCheckPresets(t, env, viewer)
	item := presetItem(t, presets, "redis", "process", "redis-server")
	status, raw := env.request(http.MethodPost, "/api/v1/checks", viewer, map[string]any{
		"name": "Redis 进程", "kind": item.Kind, "target": item.Target,
		"interval_s": 30, "server_ids": []string{srv.ID},
	})
	if status != http.StatusForbidden {
		t.Fatalf("无 check.write 时写接口应 403，实际 %d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), codeForbidden) || !strings.Contains(string(raw), "check.write") {
		t.Fatalf("权限错误应可读（含 code 与缺失权限名）: %s", raw)
	}
	// 读接口仍可用。
	if status, raw := env.request(http.MethodGet, "/api/v1/checks", viewer, nil); status != http.StatusOK {
		t.Fatalf("无 check.write 时读接口应仍可用: status=%d body=%s", status, raw)
	}

	// 连 check.read 都没有的角色：预设接口 403。
	roleKey := env.createRoleVia(admin, "无检测权限", []string{"server.read"},
		map[string]any{"mode": "all", "group_ids": []string{}, "server_ids": []string{}})
	env.createUserVia(admin, "preset-nocheck", "PresetNo-123", roleKey)
	noCheck := env.loginAs(t, "preset-nocheck", "PresetNo-123")
	status, raw = env.request(http.MethodGet, "/api/v1/checks/presets", noCheck, nil)
	if status != http.StatusForbidden {
		t.Fatalf("无 check.read 时预设接口应 403，实际 %d body=%s", status, raw)
	}
}
