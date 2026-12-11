package api

import "net/http"

// 检测项预设（IDE-32）。
//
// 契约落点：**后端下发接口**（`GET /checks/presets`，权限 `check.read`），
// 不是前端常量。理由：预设里的 kind / target / 端口 必须与检测引擎的校验口径
// （`validateCheckTarget` / `normalizeCheckParams` / checker 的进程名规则）同源，
// 放在后端才只有一份会漂移的清单；前端只负责渲染与允许用户改值。
//
// 设计约束：
//   - 预设**只填默认值**，全部字段可被用户覆盖（前端不得用预设覆盖用户已输入内容）。
//   - 预设**不写死主机地址**：tcp 类只给端口，target 由前端用「当前服务器地址」拼成
//     `host:port`（`target_from_server=true` 表示这一点）；不给任何真实 IP / 主机名。
//   - 每个预设的目标**只绑定当前服务器**：提交时用既有 `POST /checks` 的 `server_ids`
//     单元素即可，服务端不新增便捷字段（避免"两个真值来源"）。

// checkPresetItem 是一条预设检测项（前端据此填一条检测表单）。
type checkPresetItem struct {
	// Kind 是检测类型（process / tcp，均落在 `checkKinds` 白名单内）。
	Kind string `json:"kind"`
	// Target 是默认 target；`target_from_server=true` 或 `requires_target=true` 时为空串。
	Target string `json:"target"`
	// TimeoutS 是默认超时秒数（可改）。
	TimeoutS int `json:"timeout_s"`
	// Params 是默认参数（可改），已按检测类型归一化，提交时原样可用。
	Params map[string]any `json:"params"`
	// Port 是 tcp 预设端口；仅 `target_from_server=true` 时有值。
	Port int `json:"port,omitempty"`
	// TargetFromServer 为 true 时，target 必须由前端用当前服务器地址 + Port 拼成，
	// 预设本身不含主机地址。
	TargetFromServer bool `json:"target_from_server"`
	// RequiresTarget 为 true 时，用户必须填写 target（如自定义应用的进程名）。
	RequiresTarget bool `json:"requires_target"`
	// Optional 为 true 表示该项默认不勾选（如端口检测），用户可按需追加。
	Optional bool `json:"optional"`
	// Alternatives 是同一检测项可替换的 target 候选（默认 Target 已在其中）。
	Alternatives []string `json:"alternatives,omitempty"`
	// Note 是给用户看的一句说明。
	Note string `json:"note"`
}

// checkPreset 是一个可枚举的检测项预设。
type checkPreset struct {
	Key    string            `json:"key"`
	Name   string            `json:"name"`
	NameEn string            `json:"name_en"`
	Note   string            `json:"note"`
	Checks []checkPresetItem `json:"checks"`
}

// checkPresets 是预设清单的唯一定义处（顺序即 UI 展示顺序）。
//
// 新增/修改预设只改这里；`TestCheckPresetsAcceptedByChecker` 会逐条走
// `validateCheckTarget` + `normalizeCheckParams` 与真实 checker 探测，防止清单漂移。
var checkPresets = []checkPreset{
	{
		Key:    "nginx",
		Name:   "Nginx",
		NameEn: "Nginx",
		Note:   "检测 Nginx 主进程；80/443 端口检测可选（目标地址取当前服务器地址）",
		Checks: []checkPresetItem{
			{
				Kind: "process", Target: "nginx", TimeoutS: defaultCheckTimeoutS,
				Params: map[string]any{"min_count": 1},
				Note:   "Nginx master/worker 进程",
			},
			{
				Kind: "tcp", Target: "", TimeoutS: defaultCheckTimeoutS, Port: 80,
				Params: map[string]any{}, TargetFromServer: true, Optional: true,
				Note: "HTTP 端口（可选）",
			},
			{
				Kind: "tcp", Target: "", TimeoutS: defaultCheckTimeoutS, Port: 443,
				Params: map[string]any{}, TargetFromServer: true, Optional: true,
				Note: "HTTPS 端口（可选）",
			},
		},
	},
	{
		Key:    "mysql",
		Name:   "MySQL",
		NameEn: "MySQL",
		Note:   "检测 MySQL/MariaDB 主进程；3306 端口检测可选",
		Checks: []checkPresetItem{
			{
				Kind: "process", Target: "mysqld", TimeoutS: defaultCheckTimeoutS,
				Params:       map[string]any{"min_count": 1},
				Alternatives: []string{"mysqld", "mysql", "mariadbd"},
				Note:         "数据库主进程（不同发行版进程名不同，可切换备选）",
			},
			{
				Kind: "tcp", Target: "", TimeoutS: defaultCheckTimeoutS, Port: 3306,
				Params: map[string]any{}, TargetFromServer: true, Optional: true,
				Note: "数据库端口（可选）",
			},
		},
	},
	{
		Key:    "redis",
		Name:   "Redis",
		NameEn: "Redis",
		Note:   "检测 Redis 服务进程；6379 端口检测可选",
		Checks: []checkPresetItem{
			{
				Kind: "process", Target: "redis-server", TimeoutS: defaultCheckTimeoutS,
				Params:       map[string]any{"min_count": 1},
				Alternatives: []string{"redis-server", "redis"},
				Note:         "Redis 服务进程",
			},
			{
				Kind: "tcp", Target: "", TimeoutS: defaultCheckTimeoutS, Port: 6379,
				Params: map[string]any{}, TargetFromServer: true, Optional: true,
				Note: "缓存端口（可选）",
			},
		},
	},
	{
		Key:    "custom-app",
		Name:   "自定义应用",
		NameEn: "Custom app",
		Note:   "按进程名检测任意应用；进程名必填",
		Checks: []checkPresetItem{
			{
				Kind: "process", Target: "", TimeoutS: defaultCheckTimeoutS,
				Params: map[string]any{"min_count": 1}, RequiresTarget: true,
				Note: "填写进程名（与 `ps` 输出做子串匹配）",
			},
		},
	},
}

// handleListCheckPresets 处理 GET /api/v1/checks/presets。
//
// 纯静态契约、不读库、不涉及服务器范围：只要具备 `check.read` 即可取（无 `check.write`
// 的角色也能读，前端据此给出「需要 check.write」的说明而不是空白页）。
func (a *API) handleListCheckPresets(w http.ResponseWriter, r *http.Request) {
	writeData(w, http.StatusOK, checkPresets)
}
