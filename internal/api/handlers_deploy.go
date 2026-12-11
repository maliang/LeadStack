package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/maliang/leadstack/internal/auth"
	"github.com/maliang/leadstack/internal/deploy"
	"github.com/maliang/leadstack/internal/store"
)

// 部署模块的字段约束。
const (
	maxAppNameRunes = 128
	maxAppSlugLen   = 40
	// maxAppServerTagCount / maxAppServerTagRunes 限定应用绑定标签的规模（IDE-13）。
	// 只做基本卫生：上限、去空白、去重、拒绝控制字符；大小写归一化留到 v1.1。
	maxAppServerTagCount = 20
	maxAppServerTagRunes = 40
	maxVersionLen        = 64
	maxTemplateNameRunes = 128
	maxTemplateContent   = 256 << 10
	releaseListDefault   = 100
	releaseListMax       = 500
	// 发布列表分页契约（IDE-29）：默认页大小 20、上限 50。
	//
	// 与通用 parsePage 的 1-500 分开：发布列表每次都要带 runs_summary 与 targets
	// 摘要（两次聚合查询），页开太大既拖慢首屏也撑大响应；前端按「加载更多」翻页。
	// releaseListDefault/releaseListMax 仍供「不分页」路径使用，保证零回归。
	releasePageDefault   = 20
	releasePageMax       = 50
	releaseLogsDefault   = 1000
	releaseLogsMax       = 5000
	deployMaxConcurrency = 64
)

// appSlugPattern 是应用 slug 的白名单（契约第 26 节）。
var appSlugPattern = regexp.MustCompile(`^[a-z0-9-]{1,` + strconv.Itoa(maxAppSlugLen) + `}$`)

// versionPattern 是版本号白名单（契约第 26 节）：拒绝 `; rm -rf /` 之类的注入。
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,` + strconv.Itoa(maxVersionLen) + `}$`)

// rollbackToRunner 是「回滚到指定版本」的可选能力（编排器实现了才有）。
//
// 单独定义接口而不塞进 DeployOrchestrator：回滚到指定版本是本轮新增的能力，
// nil/未实现的编排器仍应正常工作（POST /releases/{id}/rollback 不带 target_release_id 走 Rollback）。
type rollbackToRunner interface {
	RollbackTo(releaseID, targetReleaseID string, serverIDs []string) (rollbackToResult, error)
}

// DeployOrchestrator 是发布异步执行的端口（由 internal/deploy 的 Executor + Runner 组合实现）。
//
// 为 nil 时创建发布仍会落库，但不会执行（run 保持 pending），便于分阶段联调。
type DeployOrchestrator interface {
	// Start 异步执行一次发布（只处理 pending 的 run）。
	Start(releaseID string)
	// Retry 重跑 failed 的 run（serverIDs 为空表示全部 failed），返回重跑数量。
	Retry(releaseID string, serverIDs []string) (int, error)
	// Rollback 回滚指定服务器（为空表示全部成功的 run），返回处理数量。
	Rollback(releaseID string, serverIDs []string) (int, error)
	// Cancel 取消仍 pending/running 的 run，返回取消数量。
	Cancel(releaseID string, serverIDs []string) (int, error)
}

// maxAppEnvKeys 是 env_keys 的披露上限（PLAN R1）：超过时截断并置 env_keys_truncated。
const maxAppEnvKeys = 64

// appPayload 是应用的对外表示（显式字段清单）。
//
// 这里刻意不再内嵌 store.App：内嵌会让任何新增列自动外泄（A8 的根因），
// 显式清单 + visibleApp 收敛函数才能保证「列表收敛了、详情忘了」不再发生（PLAN 选型 5）。
// 字段名与顺序沿用 store.App，前端与 e2e 看到的形状不变（旧字段一个都不删，R1）。
type appPayload struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	Root        *string `json:"root"`
	Description *string `json:"description"`
	CreatedAt   int64   `json:"created_at"`

	Provider        string  `json:"provider"`
	SiteName        *string `json:"site_name"`
	SitePort        *int    `json:"site_port"`
	SiteType        *string `json:"site_type"`
	HealthcheckPath *string `json:"healthcheck_path"`
	// 健康检查探测位置（迁移 0021）：server / loopback / custom + custom 的主机。
	HealthcheckProbe     string  `json:"healthcheck_probe"`
	HealthcheckProbeHost *string `json:"healthcheck_probe_host"`
	// HealthcheckTarget 是只读计算字段（生效探测地址），供界面直接展示。
	HealthcheckTarget *healthcheckTargetPayload `json:"healthcheck_target"`

	DeployMode            string  `json:"deploy_mode"`
	TargetDir             *string `json:"target_dir"`
	RestartCmd            *string `json:"restart_cmd"`
	InitScript            *string `json:"init_script"`
	EnvJSON               *string `json:"env_json"`
	KeepPaths             *string `json:"keep_paths"`
	HealthcheckPort       *int    `json:"healthcheck_port"`
	RollbackScript        *string `json:"rollback_script"`
	DeployScript          *string `json:"deploy_script"`
	DeployTemplateKind    *string `json:"deploy_template_kind"`
	DeployTemplateContent *string `json:"deploy_template_content"`

	ReleaseCount int `json:"release_count"`
	// ServerCount 是应用当前的发布目标服务器数（**始终出现**）。
	// 口径（已确认）：应用绑定标签命中的服务器数（OR 语义，与发布目标解析同源）；
	// 未绑定标签 = 调用者可见范围内服务器总数。非全局范围用户只统计范围内服务器。
	ServerCount int `json:"server_count"`
	// LastRelease 是应用最新一次发布的摘要（**始终出现**，无发布时为 null）。
	// 不省略字段：前端靠「字段存在但为 null」区分「确实没发布」与「后端太旧没这个字段」。
	LastRelease *appLastReleasePayload `json:"last_release"`
	// ServerTags 是应用绑定的发布目标服务器标签（**始终出现**，空数组表示不限制）。
	// 不用 omitempty：前端必须能区分「空数组 = 未绑定」与「字段缺失」。
	ServerTags []string `json:"server_tags"`
	// EnvKeys 是 env_json 的键名（字母序，最多 maxAppEnvKeys 个；**始终出现**）。
	EnvKeys []string `json:"env_keys"`
	// EnvKeysTruncated 仅在键名超过 maxAppEnvKeys 个时出现。
	EnvKeysTruncated bool `json:"env_keys_truncated,omitempty"`
	// Redacted 表示敏感字段已被收敛（调用者看不到环境变量值/脚本）。
	Redacted bool `json:"redacted"`
}

// appLastReleasePayload 是应用表示里的「最近一次发布」摘要。
//
// 刻意只给几个字段而不直接回 store.Release：发布详情里的 template_snapshot
// 是最大 256KB 的模板快照，列表页每行带一份既浪费带宽也没人读。
// id 供前端直接跳发布详情；created_at / started_at / finished_at 够算耗时。
type appLastReleasePayload struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	Status     string `json:"status"`
	CreatedAt  int64  `json:"created_at"`
	StartedAt  *int64 `json:"started_at"`
	FinishedAt *int64 `json:"finished_at"`
}

// appPayloadStats 是一次批量算出的应用统计字段（列表与单应用共用同一组口径）。
type appPayloadStats struct {
	ReleaseCount int
	ServerCount  int
	LastRelease  *appLastReleasePayload
}

// newAppLastReleasePayload 把最新发布转成对外摘要；nil 进 nil 出（JSON 里为 null）。
func newAppLastReleasePayload(rel *store.Release) *appLastReleasePayload {
	if rel == nil {
		return nil
	}
	return &appLastReleasePayload{
		ID:         rel.ID,
		Version:    rel.Version,
		Status:     rel.Status,
		CreatedAt:  rel.CreatedAt,
		StartedAt:  rel.StartedAt,
		FinishedAt: rel.FinishedAt,
	}
}

// appSensitiveVisible 判断调用者能否看到应用的敏感字段（R1：scope=all 且持 deploy.write）。
func (a *API) appSensitiveVisible(r *http.Request) bool {
	return a.scopeIsAll(r) && a.hasPerm(r, auth.PermDeployWrite)
}

// envKeysOf 从 env_json 现算键名（字母序、最多 maxAppEnvKeys 个，第二个返回值表示是否截断）。
//
// env_json 为 NULL/空/非法 JSON/空对象时返回空切片而不是报错（PLAN：不得因脏数据 500）。
func envKeysOf(raw *string) ([]string, bool) {
	keys := make([]string, 0, 8)
	if raw == nil {
		return keys, false
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(*raw)), &m); err != nil || len(m) == 0 {
		return keys, false
	}
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > maxAppEnvKeys {
		return keys[:maxAppEnvKeys], true
	}
	return keys, false
}

// visibleApp 把 store.App 收敛成对外表示（列表与详情共用同一收敛函数）。
//
// full=true 才带敏感字段原值（env_json / init_script / restart_cmd）；否则三者一律 null，
// 但字段保留（R1：只置 null，不删字段、不改鉴权结论）。env_keys 无论是否 full 都只给键名。
func visibleApp(app store.App, full bool, stats appPayloadStats) appPayload {
	keys, truncated := envKeysOf(app.EnvJSON)
	payload := appPayload{
		ID:                    app.ID,
		Name:                  app.Name,
		Slug:                  app.Slug,
		Root:                  app.Root,
		Description:           app.Description,
		CreatedAt:             app.CreatedAt,
		Provider:              app.Provider,
		SiteName:              app.SiteName,
		SitePort:              app.SitePort,
		SiteType:              app.SiteType,
		HealthcheckPath:       app.HealthcheckPath,
		HealthcheckProbe:      normalizeHealthProbeMode(app.HealthcheckProbe),
		HealthcheckProbeHost:  app.HealthcheckProbeHost,
		DeployMode:            app.DeployMode,
		TargetDir:             app.TargetDir,
		RestartCmd:            app.RestartCmd,
		InitScript:            app.InitScript,
		EnvJSON:               app.EnvJSON,
		KeepPaths:             app.KeepPaths,
		HealthcheckPort:       app.HealthcheckPort,
		RollbackScript:        app.RollbackScript,
		DeployScript:          app.DeployScript,
		DeployTemplateKind:    app.DeployTemplateKind,
		DeployTemplateContent: app.DeployTemplateContent,
		ReleaseCount:          stats.ReleaseCount,
		ServerCount:           stats.ServerCount,
		LastRelease:           stats.LastRelease,
		ServerTags:            appServerTagsOrEmpty(app.ServerTags),
		EnvKeys:               keys,
		EnvKeysTruncated:      truncated,
	}
	if !full {
		payload.EnvJSON = nil
		payload.InitScript = nil
		payload.RestartCmd = nil
		payload.DeployScript = nil
		payload.DeployTemplateContent = nil
		payload.Redacted = true
	}
	return payload
}

// newAppPayload 按调用者可见性构造应用表示（列表/详情/创建/更新共用）。
func (a *API) newAppPayload(r *http.Request, app store.App, stats appPayloadStats) appPayload {
	payload := visibleApp(app, a.appSensitiveVisible(r), stats)
	payload.HealthcheckTarget = a.healthcheckTargetOf(r.Context(), app)
	return payload
}

// appStatsOf 批量算出若干应用的统计字段（发布数 / 最新发布 / 服务器数）。
//
// 应用列表用一次调用覆盖所有应用：固定 3 条查询（发布数、最新发布、服务器标签），
// 不随应用数量增长——这是「列表不得 N+1」的落地方式，新增字段一律走这里。
func (a *API) appStatsOf(r *http.Request, apps []store.App) (map[string]appPayloadStats, error) {
	out := make(map[string]appPayloadStats, len(apps))
	if len(apps) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(apps))
	for _, app := range apps {
		ids = append(ids, app.ID)
	}
	summaries, err := a.st.ListAppDeploySummaries(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	serverCounts, err := a.appServerCounts(r, apps)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		summary := summaries[app.ID]
		out[app.ID] = appPayloadStats{
			ReleaseCount: summary.ReleaseCount,
			ServerCount:  serverCounts[app.ID],
			LastRelease:  newAppLastReleasePayload(summary.LastRelease),
		}
	}
	return out, nil
}

// appServerCounts 批量算出每个应用的 server_count。
//
// 口径与发布目标解析同源（IDE-25 已确认）：
//   - 应用绑定了标签：命中其中任一标签的服务器数（OR 语义，走 tagsIntersect，
//     与 serverHasAnyAppTag 是同一个实现，避免「界面显示 3 台、发布会话却拒掉 1 台」）；
//   - 未绑定标签：调用者可见范围内的服务器总数。
//
// 范围收窄：只统计 allowedServerIDList 给出的服务器，非全局范围用户看不到范围外数量。
// 整条路径只有一次服务器查询（只取 id+tags），与应用数量无关。
func (a *API) appServerCounts(r *http.Request, apps []store.App) (map[string]int, error) {
	counts := make(map[string]int, len(apps))
	if len(apps) == 0 {
		return counts, nil
	}
	refs, err := a.st.ListServerTagRefs(r.Context(), a.allowedServerIDList(r))
	if err != nil {
		return nil, err
	}
	// 服务器标签只解析一次，再对每个应用求交集（应用数量不影响解析成本）。
	serverTags := make([][]string, 0, len(refs))
	for _, ref := range refs {
		serverTags = append(serverTags, parseTags(ref.TagsJSON))
	}
	for _, app := range apps {
		n := 0
		for _, tags := range serverTags {
			if len(app.ServerTags) == 0 || tagsIntersect(tags, app.ServerTags) {
				n++
			}
		}
		counts[app.ID] = n
	}
	return counts, nil
}

// appServerTagsOrEmpty 保证对外输出是空切片而不是 nil（JSON 里恒为 []）。
func appServerTagsOrEmpty(tags []string) []string {
	if tags == nil {
		return []string{}
	}
	return tags
}

// normalizeAppServerTags 校验并归一化应用绑定的服务器标签：去首尾空白、去空项、去重，
// 并限制数量与单标签长度、拒绝控制字符。
// 本期只做基本卫生，**不做大小写归一化**（归一化属 v1.1）；也**不校验标签是否已存在**
// 于 servers.tags（存在性校验加强同样留到 v1.1，否则会阻断「先绑标签、再加服务器」的用法）。
func normalizeAppServerTags(in []string) ([]string, error) {
	if len(in) > maxAppServerTagCount {
		return nil, fmt.Errorf("server_tags 最多 %d 个", maxAppServerTagCount)
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, tag := range in {
		t := strings.TrimSpace(tag)
		if t == "" {
			continue
		}
		if utf8.RuneCountInString(t) > maxAppServerTagRunes {
			return nil, fmt.Errorf("标签 %q 长度超过 %d 个字符", t, maxAppServerTagRunes)
		}
		if strings.ContainsFunc(t, unicode.IsControl) {
			return nil, fmt.Errorf("标签 %q 不能包含控制字符", t)
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

// tagsIntersect 判断两组标签是否有交集（OR 语义，精确相等——不做大小写归一化，
// 与 normalizeAppServerTags 的「本期不做归一化」保持一致）。
//
// 单独抽出来是因为批量口径计算需要先解析一次服务器标签再反复比对；
// 抽成原语而不是另写一套循环，保证 releaseTargetServers / 批量统计永远同源。
func tagsIntersect(serverTags, appTags []string) bool {
	for _, want := range appTags {
		for _, got := range serverTags {
			if got == want {
				return true
			}
		}
	}
	return false
}

// serverHasAnyAppTag 判断服务器标签是否命中应用绑定标签（OR 语义，与 GET /servers?tag= 口径一致）。
func serverHasAnyAppTag(serverTagsJSON string, appTags []string) bool {
	return tagsIntersect(parseTags(serverTagsJSON), appTags)
}

// unmatchedAppTagTargets 是**创建/重试/回滚共用的唯一判定**：
// 应用未绑定标签（空数组）时直接返回空——存量应用行为完全不变；
// 绑定了标签时，每个目标服务器必须持其中任一标签，返回不匹配的服务器（保持入参顺序）。
func unmatchedAppTagTargets(app *store.App, targets []store.Server) []store.Server {
	if app == nil || len(app.ServerTags) == 0 {
		return nil
	}
	out := make([]store.Server, 0, len(targets))
	for _, srv := range targets {
		if !serverHasAnyAppTag(srv.TagsJSON, app.ServerTags) {
			out = append(out, srv)
		}
	}
	return out
}

// writeAppTagTargetMismatch 输出越界目标的 400 报文：点名哪几台服务器不匹配。
func writeAppTagTargetMismatch(w http.ResponseWriter, app *store.App, mismatched []store.Server) {
	names := make([]string, 0, len(mismatched))
	for _, srv := range mismatched {
		names = append(names, fmt.Sprintf("%s(%s)", srv.Name, srv.ID))
	}
	writeError(w, http.StatusBadRequest, codeInvalidArgument,
		fmt.Sprintf("目标服务器不在应用绑定标签 [%s] 范围内，以下服务器未持有任一标签: %s",
			strings.Join(app.ServerTags, ", "), strings.Join(names, "、")))
}

// loadTargetServers 按 ID 读取目标服务器；任一不存在直接返回存储错误（404）。
func (a *API) loadTargetServers(ctx context.Context, ids []string) ([]store.Server, error) {
	out := make([]store.Server, 0, len(ids))
	for _, id := range ids {
		srv, err := a.st.GetServer(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *srv)
	}
	return out, nil
}

// enforceAppTagTargets 让重试/回滚复用与创建同一个判定（IDE-13）。
//
// 只在调用方**显式指定**目标服务器时生效：不指定时目标集来自发布单本身，
// 它在创建时已经校验过，重跑/回滚不应因为事后改标签而被拦住（运维可恢复性）。
// 应用已被删除的孤儿发布不做拦截。返回 false 表示已写出错误响应。
func (a *API) enforceAppTagTargets(w http.ResponseWriter, r *http.Request, appID string, serverIDs []string, explicit bool) bool {
	if !explicit || len(serverIDs) == 0 {
		return true
	}
	app, err := a.st.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return true
		}
		a.writeStoreError(w, r, err)
		return false
	}
	return a.checkAppTagTargets(w, r, app, serverIDs)
}

// checkAppTagTargets 是创建/重试/回滚共用的入口：读服务器 → 统一判定 → 写 400。
// 返回 false 表示已写出错误响应，调用方应直接 return。
// 服务器不存在时走存储错误映射（保持原有 404 语义）；孤儿发布（应用已删除）不做拦截。
func (a *API) checkAppTagTargets(w http.ResponseWriter, r *http.Request, app *store.App, serverIDs []string) bool {
	if app == nil || len(app.ServerTags) == 0 {
		return true
	}
	targets, err := a.loadTargetServers(r.Context(), serverIDs)
	if err != nil {
		a.writeStoreError(w, r, err)
		return false
	}
	if mismatched := unmatchedAppTagTargets(app, targets); len(mismatched) > 0 {
		writeAppTagTargetMismatch(w, app, mismatched)
		return false
	}
	return true
}

// validateAppRecipe 校验应用内联部署方案；空值表示继续使用发布时选择的模板。
func validateAppRecipe(app *store.App) error {
	if app.DeployScript != nil && len(*app.DeployScript) > maxTemplateContent {
		return fmt.Errorf("deploy_script 不能超过 %d 字节", maxTemplateContent)
	}
	if app.DeployTemplateContent != nil && len(*app.DeployTemplateContent) > maxTemplateContent {
		return fmt.Errorf("deploy_template_content 不能超过 %d 字节", maxTemplateContent)
	}
	if app.DeployTemplateKind != nil {
		switch strings.TrimSpace(*app.DeployTemplateKind) {
		case "", store.TemplateKindBinary, store.TemplateKindCompose, store.TemplateKindSystemd:
		default:
			return errors.New("deploy_template_kind 只能是 binary/compose/systemd")
		}
	}
	return nil
}

// appDefaultRecipe 返回应用内是否已有完整默认方案。
// inline=false 表示旧应用没有内联方案，发布仍需手动选择模板。
func appDefaultRecipe(app *store.App) (kind, content string, inline bool) {
	kind = store.TemplateKindBinary
	if app.DeployTemplateKind != nil && strings.TrimSpace(*app.DeployTemplateKind) != "" {
		kind = strings.TrimSpace(*app.DeployTemplateKind)
	}
	switch app.DeployMode {
	case store.DeployModeScript:
		if app.DeployScript != nil && strings.TrimSpace(*app.DeployScript) != "" {
			return store.TemplateKindBinary, *app.DeployScript, true
		}
	case store.DeployModeInplace:
		// 原地更新不需要模板内容；制品由发布表单选择。
		return store.TemplateKindBinary, "", true
	default:
		if app.DeployTemplateContent != nil && strings.TrimSpace(*app.DeployTemplateContent) != "" {
			return kind, *app.DeployTemplateContent, true
		}
		// binary 方案允许为空，表示发布后不额外重启；compose/systemd 必须有内容。
		// 只有显式写入 kind 的新应用才算内联方案，避免旧应用被误判为空启动脚本。
		if app.DeployTemplateKind != nil && kind == store.TemplateKindBinary {
			return kind, "", true
		}
		if app.Provider == store.AppProviderBaota {
			return store.TemplateKindBinary, "", true
		}
	}
	return kind, "", false
}

// resolveReleaseRecipe 解析一次发布实际使用的模板快照。
// 优先使用显式 template_id；没有时使用应用内联方案。template.ID 为空表示内联方案。
func (a *API) resolveReleaseRecipe(ctx context.Context, app *store.App, templateID string) (*store.DeployTemplate, error) {
	templateID = strings.TrimSpace(templateID)
	if templateID != "" {
		tmpl, err := a.st.GetDeployTemplate(ctx, templateID)
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	}
	kind, content, inline := appDefaultRecipe(app)
	if !inline {
		return nil, errors.New("应用还没有默认部署方案，请先在应用设置中填写，或发布时选择模板")
	}
	if kind != store.TemplateKindBinary && strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("%s 方案内容不能为空", kind)
	}
	if app.DeployMode == store.DeployModeScript && strings.TrimSpace(content) == "" {
		return nil, errors.New("自定义脚本模式需要填写更新脚本")
	}
	return &store.DeployTemplate{ID: "", Name: "应用默认方案", Kind: kind, Content: content}, nil
}

// releaseDetailPayload 是发布详情的对外表示。
type releaseDetailPayload struct {
	Release store.Release      `json:"release"`
	Runs    []store.ReleaseRun `json:"runs"`
}

// createReleaseResponse 是创建发布的响应（立即返回，执行在后台）。
type createReleaseResponse struct {
	Release store.Release     `json:"release"`
	Runs    []releaseRunBrief `json:"runs"`
}

// releaseRunBrief 是创建响应里的精简 run。
type releaseRunBrief struct {
	ServerID string `json:"server_id"`
	Status   string `json:"status"`
}

// releaseLogsPayload 是日志增量响应。
type releaseLogsPayload struct {
	Logs []store.ReleaseLog `json:"logs"`
}

// artifactUploadResponse 是上传响应。
type artifactUploadResponse struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// ------------------------------------------------ 应用 ------------------------------------------------

// handleListApps 处理 GET /api/v1/apps。
func (a *API) handleListApps(w http.ResponseWriter, r *http.Request) {
	apps, err := a.st.ListApps(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	out := make([]appPayload, 0, len(apps))
	stats, err := a.appStatsOf(r, apps)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	for _, app := range apps {
		out = append(out, a.newAppPayload(r, app, stats[app.ID]))
	}
	writeData(w, http.StatusOK, out)
}

// handleCreateApp 处理 POST /api/v1/apps。
func (a *API) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name                  string `json:"name"`
		Slug                  string `json:"slug"`
		Root                  string `json:"root"`
		Description           string `json:"description"`
		Provider              string `json:"provider"`
		SiteName              string `json:"site_name"`
		SitePort              *int   `json:"site_port"`
		SiteType              string `json:"site_type"`
		HealthcheckPath       string `json:"healthcheck_path"`
		HealthcheckProbe      string `json:"healthcheck_probe"`
		HealthcheckProbeHost  string `json:"healthcheck_probe_host"`
		DeployMode            string `json:"deploy_mode"`
		TargetDir             string `json:"target_dir"`
		RestartCmd            string `json:"restart_cmd"`
		InitScript            string `json:"init_script"`
		EnvJSON               string `json:"env_json"`
		KeepPaths             string `json:"keep_paths"`
		HealthcheckPort       *int   `json:"healthcheck_port"`
		RollbackScript        string `json:"rollback_script"`
		DeployScript          string `json:"deploy_script"`
		DeployTemplateKind    string `json:"deploy_template_kind"`
		DeployTemplateContent string `json:"deploy_template_content"`
		// ServerTags 是绑定的发布目标服务器标签；不传/空数组 = 不限制（全量发布）。
		ServerTags *[]string `json:"server_tags"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if err := validateText("name", name, maxAppNameRunes, true); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	slug := strings.ToLower(strings.TrimSpace(req.Slug))
	if !appSlugPattern.MatchString(slug) {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			fmt.Sprintf("slug 必须是 %d 位以内的 [a-z0-9-]", maxAppSlugLen))
		return
	}
	app := &store.App{
		ID:        uuid.NewString(),
		Name:      name,
		Slug:      slug,
		CreatedAt: a.nowMS(),
		Provider:  store.AppProviderBuiltin,
	}
	if site, err := a.normalizeAppSite(req.Provider, req.SiteName, req.SitePort, req.SiteType, req.HealthcheckPath); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	} else {
		app.Provider = site.Provider
		app.SiteName = site.SiteName
		app.SitePort = site.SitePort
		app.SiteType = site.SiteType
		app.HealthcheckPath = site.HealthcheckPath
	}
	dv2, err := normalizeAppDeployV2(
		strPtrOrNil(req.DeployMode), strPtrOrNil(req.TargetDir), strPtrOrNil(req.RestartCmd),
		strPtrOrNil(req.InitScript), strPtrOrNil(req.EnvJSON), strPtrOrNil(req.KeepPaths),
		strPtrOrNil(req.RollbackScript), req.HealthcheckPort)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	app.DeployMode = store.DeployModeRelease
	if dv2.DeployMode != nil {
		app.DeployMode = *dv2.DeployMode
	}
	app.TargetDir = dv2.TargetDir
	app.RestartCmd = dv2.RestartCmd
	app.InitScript = dv2.InitScript
	app.EnvJSON = dv2.EnvJSON
	app.KeepPaths = dv2.KeepPaths
	app.HealthcheckPort = dv2.HealthcheckPort
	// 创建时没有「已配置」可清，0 一律不落库（否则读回界面会显示 0）。
	if app.HealthcheckPort != nil && *app.HealthcheckPort <= 0 {
		app.HealthcheckPort = nil
	}
	app.RollbackScript = dv2.RollbackScript
	// 探测位置（迁移 0021）：不传就是默认 server。
	probe, perr := normalizeProbePatch(strPtrOrNil(req.HealthcheckProbe))
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, perr.Error())
		return
	}
	probeHost, herr := normalizeProbeHost(req.HealthcheckProbeHost)
	if herr != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, herr.Error())
		return
	}
	if probe == store.HealthProbeCustom && probeHost == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"选「自定义主机」时必须填写 healthcheck_probe_host（只填主机，端口由 healthcheck_port 决定，为空则用 site_port）")
		return
	}
	app.HealthcheckProbe = probe
	app.HealthcheckProbeHost = strPtrOrNil(probeHost)
	app.DeployScript = strPtrOrNil(req.DeployScript)
	app.DeployTemplateKind = strPtrOrNil(req.DeployTemplateKind)
	app.DeployTemplateContent = strPtrOrNil(req.DeployTemplateContent)
	tags := []string{}
	if req.ServerTags != nil {
		normalized, terr := normalizeAppServerTags(*req.ServerTags)
		if terr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, terr.Error())
			return
		}
		tags = normalized
	}
	app.ServerTags = tags
	if err := validateAppRecipe(app); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	if req.Root != "" {
		root := strings.TrimSpace(req.Root)
		if !strings.HasPrefix(root, "/") {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "root 必须是绝对路径")
			return
		}
		app.Root = &root
	}
	if (app.DeployMode == store.DeployModeInplace || app.DeployMode == store.DeployModeScript) &&
		app.TargetDir == nil && app.Root == nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"inplace/script 模式需要 target_dir 或 root")
		return
	}
	if req.Description != "" {
		desc := strings.TrimSpace(req.Description)
		app.Description = &desc
	}
	if err := a.st.CreateApp(r.Context(), app); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("创建应用", "app_id", app.ID, "slug", app.Slug)
	// 新应用还没有发布，但 server_count 必须立刻是真的（否则列表会再次出现「恒 0」）。
	stats, err := a.appStatsOf(r, []store.App{*app})
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeData(w, http.StatusCreated, a.newAppPayload(r, *app, stats[app.ID]))
}

// handleGetApp 处理 GET /api/v1/apps/{id}。
func (a *API) handleGetApp(w http.ResponseWriter, r *http.Request) {
	app, err := a.loadApp(w, r)
	if err != nil {
		return
	}
	stats, err := a.appStatsOf(r, []store.App{*app})
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, a.newAppPayload(r, *app, stats[app.ID]))
}

// handlePatchApp 处理 PATCH /api/v1/apps/{id}。
func (a *API) handlePatchApp(w http.ResponseWriter, r *http.Request) {
	app, err := a.loadApp(w, r)
	if err != nil {
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Root        *string `json:"root"`
		Description *string `json:"description"`
		Provider    *string `json:"provider"`
		SiteName    *string `json:"site_name"`
		SitePort    *int    `json:"site_port"`
		SiteType    *string `json:"site_type"`
		// HealthcheckPath 与 HealthcheckPort 需要区分「缺键 / 显式 null / 有值」：
		// 界面清空发的是显式 null，用 *string 会与「没传」混在一起（IDE-7）。
		HealthcheckPath patchString `json:"healthcheck_path"`
		// 探测位置（IDE-8）沿用同一套三态语义。
		HealthcheckProbe      patchString `json:"healthcheck_probe"`
		HealthcheckProbeHost  patchString `json:"healthcheck_probe_host"`
		DeployMode            *string     `json:"deploy_mode"`
		TargetDir             *string     `json:"target_dir"`
		RestartCmd            *string     `json:"restart_cmd"`
		InitScript            *string     `json:"init_script"`
		EnvJSON               *string     `json:"env_json"`
		KeepPaths             *string     `json:"keep_paths"`
		HealthcheckPort       patchInt    `json:"healthcheck_port"`
		RollbackScript        *string     `json:"rollback_script"`
		DeployScript          *string     `json:"deploy_script"`
		DeployTemplateKind    *string     `json:"deploy_template_kind"`
		DeployTemplateContent *string     `json:"deploy_template_content"`
		// ServerTags 三态：缺键 = 不改；[] = 清空绑定；非空 = 整体覆盖（PATCH 语义）。
		ServerTags *[]string `json:"server_tags"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.Name == nil && req.Root == nil && req.Description == nil && req.Provider == nil &&
		req.SiteName == nil && req.SitePort == nil && req.SiteType == nil && !req.HealthcheckPath.Set &&
		!req.HealthcheckProbe.Set && !req.HealthcheckProbeHost.Set &&
		req.DeployMode == nil && req.TargetDir == nil && req.RestartCmd == nil && req.InitScript == nil &&
		req.EnvJSON == nil && req.KeepPaths == nil && !req.HealthcheckPort.Set && req.RollbackScript == nil &&
		req.DeployScript == nil && req.DeployTemplateKind == nil && req.DeployTemplateContent == nil &&
		req.ServerTags == nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"至少需要提供 name/root/description/provider/site_name/site_port/site_type/healthcheck_path/healthcheck_probe/server_tags 之一")
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if err := validateText("name", name, maxAppNameRunes, true); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		req.Name = &name
	}
	if req.Root != nil {
		root := strings.TrimSpace(*req.Root)
		if root != "" && !strings.HasPrefix(root, "/") {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "root 必须是绝对路径")
			return
		}
		req.Root = &root
	}
	if req.ServerTags != nil {
		normalized, terr := normalizeAppServerTags(*req.ServerTags)
		if terr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, terr.Error())
			return
		}
		req.ServerTags = &normalized
	}
	// provider 与站点配置单独更新（PATCH 语义，nil 表示不改；healthcheck_path 三态）。
	if req.Provider != nil || req.SiteName != nil || req.SitePort != nil || req.SiteType != nil || req.HealthcheckPath.Set {
		site, serr := a.normalizeAppSitePatch(req.Provider, req.SiteName, req.SitePort, req.SiteType, req.HealthcheckPath)
		if serr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, serr.Error())
			return
		}
		var providerPtr *string
		if site.Provider != "" {
			v := site.Provider
			providerPtr = &v
		}
		if err := a.st.UpdateAppSite(r.Context(), app.ID, providerPtr, site.SiteName, site.SiteType, site.HealthcheckPath, site.SitePort); err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	}
	// 探测位置（IDE-8）：缺键 = 不改；显式 null / 空串 = 回到默认 server；有值 = 设值。
	if req.HealthcheckProbe.Set || req.HealthcheckProbeHost.Set {
		probe, host, perr := resolveAppProbePatch(*app, req.HealthcheckProbe, req.HealthcheckProbeHost)
		if perr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, perr.Error())
			return
		}
		if err := a.st.UpdateAppProbe(r.Context(), app.ID, probe, host); err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	}
	if req.DeployMode != nil || req.TargetDir != nil || req.RestartCmd != nil || req.InitScript != nil ||
		req.EnvJSON != nil || req.KeepPaths != nil || req.HealthcheckPort.Set || req.RollbackScript != nil {
		// 三态 → 规整函数的入参：缺键 = nil（不改）；显式 null = 0（历史契约里 0 即清除）；有值原样。
		healthPort := req.HealthcheckPort.Value
		if req.HealthcheckPort.Set && healthPort == nil {
			zero := 0
			healthPort = &zero
		}
		dv2, derr := normalizeAppDeployV2(req.DeployMode, req.TargetDir, req.RestartCmd, req.InitScript, req.EnvJSON, req.KeepPaths, req.RollbackScript, healthPort)
		if derr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, derr.Error())
			return
		}
		if err := a.st.UpdateAppDeploy(r.Context(), app.ID, dv2.DeployMode, dv2.TargetDir, dv2.RestartCmd,
			dv2.InitScript, dv2.EnvJSON, dv2.KeepPaths, dv2.RollbackScript, dv2.HealthcheckPort); err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	}
	if req.DeployScript != nil || req.DeployTemplateKind != nil || req.DeployTemplateContent != nil {
		probe := *app
		if req.DeployScript != nil {
			probe.DeployScript = req.DeployScript
		}
		if req.DeployTemplateKind != nil {
			probe.DeployTemplateKind = req.DeployTemplateKind
		}
		if req.DeployTemplateContent != nil {
			probe.DeployTemplateContent = req.DeployTemplateContent
		}
		if verr := validateAppRecipe(&probe); verr != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, verr.Error())
			return
		}
		if err := a.st.UpdateAppRecipe(r.Context(), app.ID, req.DeployScript, req.DeployTemplateKind, req.DeployTemplateContent); err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	}
	updated, err := a.st.UpdateApp(r.Context(), app.ID, req.Name, req.Root, req.Description, req.ServerTags)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	// 标签可能刚变，server_count 必须跟着重算；发布信息也一并刷新，保持四个端点同口径。
	stats, err := a.appStatsOf(r, []store.App{*updated})
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, a.newAppPayload(r, *updated, stats[updated.ID]))
}

// handleDeleteApp 处理 DELETE /api/v1/apps/{id}（有发布记录时 409）。
func (a *API) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	app, err := a.loadApp(w, r)
	if err != nil {
		return
	}
	if err := a.st.DeleteApp(r.Context(), app.ID); err != nil {
		if errors.Is(err, store.ErrConflict) {
			a.logger.Warn("删除应用被拒绝：仍有发布记录", "app_id", app.ID)
		}
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("删除应用", "app_id", app.ID, "slug", app.Slug)
	writeData(w, http.StatusOK, map[string]any{"id": app.ID})
}

// loadApp 读取路径上的应用。
func (a *API) loadApp(w http.ResponseWriter, r *http.Request) (*store.App, error) {
	id := chi.URLParam(r, "appID")
	if id == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少应用 ID")
		return nil, errors.New("缺少应用 ID")
	}
	app, err := a.st.GetApp(r.Context(), id)
	if err != nil {
		a.writeStoreError(w, r, err)
		return nil, err
	}
	return app, nil
}

// ------------------------------------------------ 模板 ------------------------------------------------

// handleListTemplates 处理 GET /api/v1/templates。
func (a *API) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := a.st.ListDeployTemplates(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if templates == nil {
		templates = []store.DeployTemplate{}
	}
	writeData(w, http.StatusOK, templates)
}

// handleCreateTemplate 处理 POST /api/v1/templates。
func (a *API) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if err := validateText("name", name, maxTemplateNameRunes, true); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if !isValidTemplateKind(kind) {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "kind 只能是 compose|systemd|binary")
		return
	}
	// binary 模板允许为空：表示「本次发布不需要重启服务」（宝塔面板通道也复用这一点，
	// 由面板负责解压生效，不需要启动脚本）。compose/systemd 必须给出内容。
	if strings.TrimSpace(req.Content) == "" && kind != store.TemplateKindBinary {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "content 不能为空")
		return
	}
	if len(req.Content) > maxTemplateContent {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "content 过大")
		return
	}
	nowMS := a.nowMS()
	tmpl := &store.DeployTemplate{
		ID: uuid.NewString(), Name: name, Kind: kind, Content: req.Content,
		CreatedAt: nowMS, UpdatedAt: nowMS,
	}
	if err := a.st.CreateDeployTemplate(r.Context(), tmpl); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("创建部署模板", "template_id", tmpl.ID, "kind", tmpl.Kind)
	writeData(w, http.StatusCreated, tmpl)
}

// handleGetTemplate 处理 GET /api/v1/templates/{id}。
func (a *API) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.loadTemplate(w, r)
	if err != nil {
		return
	}
	writeData(w, http.StatusOK, tmpl)
}

// handlePatchTemplate 处理 PATCH /api/v1/templates/{id}（已发布快照不受影响）。
func (a *API) handlePatchTemplate(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.loadTemplate(w, r)
	if err != nil {
		return
	}
	var req struct {
		Name    *string `json:"name"`
		Kind    *string `json:"kind"`
		Content *string `json:"content"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.Name == nil && req.Kind == nil && req.Content == nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "至少需要提供 name/kind/content 之一")
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if err := validateText("name", name, maxTemplateNameRunes, true); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
			return
		}
		req.Name = &name
	}
	if req.Kind != nil {
		k := strings.TrimSpace(*req.Kind)
		if !isValidTemplateKind(k) {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "kind 只能是 compose|systemd|binary")
			return
		}
		req.Kind = &k
	}
	if req.Content != nil && len(*req.Content) > maxTemplateContent {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "content 过大")
		return
	}
	updated, err := a.st.UpdateDeployTemplate(r.Context(), tmpl.ID, req.Name, req.Kind, req.Content, a.nowMS())
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, updated)
}

// handleDeleteTemplate 处理 DELETE /api/v1/templates/{id}。
func (a *API) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.loadTemplate(w, r)
	if err != nil {
		return
	}
	if err := a.st.DeleteDeployTemplate(r.Context(), tmpl.ID); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, map[string]any{"id": tmpl.ID})
}

// handleRenderTemplate 处理 POST /api/v1/templates/{id}/render：**只渲染，不执行任何命令**。
func (a *API) handleRenderTemplate(w http.ResponseWriter, r *http.Request) {
	tmpl, err := a.loadTemplate(w, r)
	if err != nil {
		return
	}
	var req struct {
		Vars map[string]string `json:"vars"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	if req.Vars == nil {
		req.Vars = map[string]string{}
	}
	rendered, err := deployRender(tmpl.Content, req.Vars)
	if err != nil {
		// 未知占位符 / 变量非法：按契约返回 422（脚本接受 400 或 422）
		writeError(w, http.StatusUnprocessableEntity, codeInvalidArgument, "模板渲染失败: "+err.Error())
		return
	}
	writeData(w, http.StatusOK, map[string]any{"content": rendered})
}

// loadTemplate 读取路径上的模板。
func (a *API) loadTemplate(w http.ResponseWriter, r *http.Request) (*store.DeployTemplate, error) {
	id := chi.URLParam(r, "templateID")
	if id == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少模板 ID")
		return nil, errors.New("缺少模板 ID")
	}
	tmpl, err := a.st.GetDeployTemplate(r.Context(), id)
	if err != nil {
		a.writeStoreError(w, r, err)
		return nil, err
	}
	return tmpl, nil
}

// normalizeSHA256 校验并归一化 url 制品的 sha256（64 位 hex，允许大写并转小写）。
//
// 缺失时返回明确的产品提示：url 制品必须提供 sha256，否则部署无法校验、回滚没有保障。
func normalizeSHA256(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", errors.New("url 制品必须提供 sha256（可用 shasum -a 256 <文件> 计算）")
	}
	if len(v) != 64 {
		return "", fmt.Errorf("sha256 必须是 64 位十六进制字符串，实际长度 %d", len(v))
	}
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return "", errors.New("sha256 只能包含十六进制字符 0-9a-f")
		}
	}
	return v, nil
}

// isValidTemplateKind 校验模板类型。
func isValidTemplateKind(kind string) bool {
	switch kind {
	case store.TemplateKindCompose, store.TemplateKindSystemd, store.TemplateKindBinary:
		return true
	default:
		return false
	}
}

// ------------------------------------------------ 制品 ------------------------------------------------

// handleCreateArtifact 处理 POST /api/v1/artifacts。
//
// 两种形态：
//   - multipart 上传（`file` 字段）：服务端落盘并**自行计算 sha256**；
//   - JSON `{kind:"url",url,sha256,size_bytes?}`：只登记元数据（发布时才下载）。
//
// 产品口径（部署 裁决）：**url 制品必须提供 sha256**。原因是目标机下载后必须校验，
// 校验通过才切换 current —— 这是「失败不破坏上一版本、回滚有意义」的前提；
// 缺 sha256 一律在登记阶段 400（fail fast），而不是等到发布执行时才失败。
func (a *API) handleCreateArtifact(w http.ResponseWriter, r *http.Request) {
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		a.handleUploadArtifact(w, r)
		return
	}

	var req struct {
		Kind      string `json:"kind"`
		URL       string `json:"url"`
		SHA256    string `json:"sha256"`
		SizeBytes int64  `json:"size_bytes"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"请求体格式错误（上传请用 multipart，url 登记请传 {kind,url,sha256}）: "+err.Error())
		return
	}
	kind := strings.TrimSpace(req.Kind)
	rawURL := strings.TrimSpace(req.URL)
	if kind == "" {
		kind = store.ArtifactKindURL
	}
	if kind != store.ArtifactKindURL {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			"JSON 登记只支持 kind=url；上传文件请用 multipart/form-data")
		return
	}
	normalized, err := normalizeServerURL(rawURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "url 不合法: "+err.Error())
		return
	}

	// url 制品必须带 sha256：目标机靠它校验下载内容（校验通过才切 current）。
	sha, err := normalizeSHA256(req.SHA256)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	if req.SizeBytes < 0 {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "size_bytes 不能为负数")
		return
	}

	// url 制品此时只登记元数据，**发布时才下载**（契约第 23 节）。
	artifact := &store.Artifact{
		ID: uuid.NewString(), Kind: store.ArtifactKindURL,
		Location: normalized, SHA256: &sha, SizeBytes: req.SizeBytes, CreatedAt: a.nowMS(),
	}
	if err := a.st.CreateArtifact(r.Context(), artifact); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("登记 url 制品", "artifact_id", artifact.ID, "url", normalized, "sha256", sha)
	writeData(w, http.StatusCreated, artifactUploadResponse{
		ID: artifact.ID, Kind: artifact.Kind, SHA256: sha, SizeBytes: artifact.SizeBytes,
	})
}

// handleUploadArtifact 处理 multipart 上传。
func (a *API) handleUploadArtifact(w http.ResponseWriter, r *http.Request) {
	if a.artifacts == nil {
		writeError(w, http.StatusServiceUnavailable, codeInternal, "制品存储未启用")
		return
	}
	maxBytes := a.artifacts.MaxBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		if isBodyTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidArgument,
				fmt.Sprintf("制品超过 %d 字节上限", maxBytes))
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "解析 multipart 失败: "+err.Error())
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			if err := r.MultipartForm.RemoveAll(); err != nil {
				a.logger.Debug("清理上传临时文件失败", "err", err)
			}
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少 file 字段")
		return
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			a.logger.Debug("关闭上传文件失败", "err", cerr)
		}
	}()

	artifactID := uuid.NewString()
	sha, size, err := a.artifacts.Save(artifactID, file)
	if err != nil {
		if errors.Is(err, errArtifactTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidArgument,
				fmt.Sprintf("制品超过 %d 字节上限", maxBytes))
			return
		}
		a.internalError(w, r, err)
		return
	}

	artifact := &store.Artifact{
		ID: artifactID, Kind: store.ArtifactKindUpload, Location: artifactID,
		SHA256: &sha, SizeBytes: size, CreatedAt: a.nowMS(),
	}
	if err := a.st.CreateArtifact(r.Context(), artifact); err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("上传制品完成",
		"artifact_id", artifact.ID, "filename", header.Filename, "size_bytes", size, "sha256", sha)
	writeData(w, http.StatusCreated, artifactUploadResponse{
		ID: artifact.ID, Kind: artifact.Kind, SHA256: sha, SizeBytes: size,
	})
}

// handleDownloadArtifact 处理 GET /api/v1/artifacts/{id}/download（供目标机拉取 upload 制品）。
func (a *API) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	if a.artifacts == nil {
		writeError(w, http.StatusServiceUnavailable, codeInternal, "制品存储未启用")
		return
	}
	id := chi.URLParam(r, "artifactID")
	artifact, err := a.st.GetArtifact(r.Context(), id)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	if artifact.Kind != store.ArtifactKindUpload {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "该制品不是上传类型")
		return
	}
	file, err := a.artifacts.Open(artifact.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, codeNotFound, "制品文件不存在")
		return
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			a.logger.Debug("关闭制品文件失败", "err", cerr)
		}
	}()
	info, err := file.Stat()
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if artifact.SHA256 != nil {
		w.Header().Set("X-Checksum-Sha256", *artifact.SHA256)
	}
	http.ServeContent(w, r, artifact.ID, info.ModTime(), file)
}

// isBodyTooLarge 判断是否为 MaxBytesReader 触发的超限错误。
func isBodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr) || strings.Contains(err.Error(), "request body too large")
}

// ------------------------------------------------ 发布 ------------------------------------------------

// releasePageParams 解析发布列表的 ?limit=&cursor=。
//
// 与通用 parsePage 的差别只有两点：只有 cursor 也算分页（页大小回落到 20），以及
// 页大小上限是 50。cursor 的编解码复用同一份实现（不透明字符串，客户端不应解析）。
func releasePageParams(r *http.Request) (pageParams, error) {
	return parsePageValues(r.URL.Query().Get("limit"), r.URL.Query().Get("cursor"), releasePageDefault, releasePageMax)
}

// handleListReleases 处理 GET /api/v1/releases。
func (a *API) handleListReleases(w http.ResponseWriter, r *http.Request) {
	params, perr := releasePageParams(r)
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, perr.Error())
		return
	}
	// 分页时多取 1 条判断 has_more：比「先 COUNT 再取页」少一次查询，也不会在并发
	// 写入时出现「说有下一页、翻过去是空页」。OFFSET 必须下推到 SQL，不能取完再切。
	fetchLimit := releaseListDefault
	offset := 0
	if params.Paged {
		fetchLimit = params.Limit + 1
		offset = params.Offset
	}
	filter := store.ReleaseFilter{
		AppID:  strings.TrimSpace(r.URL.Query().Get("app_id")),
		Status: strings.TrimSpace(r.URL.Query().Get("status")),
		Limit:  fetchLimit,
		Offset: offset,
	}
	// 范围过滤下沉到 SQL：必须让 LIMIT 作用在「目标服务器 ∩ 调用者范围」之后。
	// 否则范围用户只看得到全局最新 N 条，自己那条更早的发布被截掉，前端会误报
	// 「你所授权分组与服务器范围内暂无发布记录」（F2）。allowedServerIDList 返回
	// nil 表示全局范围（不加限制），与告警概览用的是同一可见性来源。
	//
	// 注意：这里**只**做「可见性收窄」，不承担任何「为了看到更多而放宽」的职责。
	scopeIDs := a.allowedServerIDList(r)
	scopeRestricted := scopeIDs != nil
	if scopeRestricted {
		if len(scopeIDs) == 0 {
			// 范围内没有任何服务器：直接回空页，不查库（也避免 SQL 出现 IN ()）。
			// 带上 empty_reason，前端才能说清「账号未授权任何服务器」而不是一片空白。
			//
			// 与 server_id 同用也一样：空范围是**调用者**的事实，不是目标服务器的事实，
			// 不泄露「这台机器有没有发布」。
			_, _, meta := params.window(0)
			writeReleaseList(w, params, []store.Release{}, meta, releaseEmptyReasonScopeEmpty)
			return
		}
		filter.ServerIDs = scopeIDs
	}
	// ?server_id= 是「这台机器参与过哪些发布」（服务器详情「发布」tab 用），可与
	// app_id / status / 分页 / 范围自由组合。它与 ServerIDs 是两种语义：ServerIDs 是
	// 范围交集（any-of），ServerID 必须是这一台（exact）——具体的泄露场景见 store.
	// ReleaseFilter.ServerID 的注释。
	serverID := strings.TrimSpace(r.URL.Query().Get("server_id"))
	if serverID != "" {
		// 范围外服务器：不查库，直接回与「这台机器确实没有发布」一模一样的空响应。
		//
		// 为什么不能交给 SQL 的 ServerID 条件自己处理：该服务器的发布可能同时打到了
		// 范围内另一台，于是范围 EXISTS 会放过它，结果就泄露了「这台机器参与过某次
		// 发布」。反过来报 403/404 也不行——那会把「存在但你看不到」与「不存在」
		// 区分开（§53.3）。因此这里收窄成空集，前端拿到正常空态。
		//
		// 空集不归因（不带 empty_reason）：见下面归因分支的说明，范围外与「确实没有
		// 发布」必须逐字节一致。
		if !a.canAccessServer(r, serverID) {
			_, _, meta := params.window(0)
			writeReleaseList(w, params, []store.Release{}, meta, "")
			return
		}
		filter.ServerID = serverID
	}
	releases, err := a.st.ListReleases(r.Context(), filter)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if releases == nil {
		releases = []store.Release{}
	}
	// 兜底复核（契约 §53.3）只在 **不分页** 路径保留：SQL 已按范围过滤，这里再按
	// release_runs 交集复核一次，覆盖「SQL 过滤被误删」与「范围在请求中途变化」。
	//
	// 分页路径不做内存过滤：OFFSET 已经在 SQL 里生效，若这里再丢一行，页边界就会
	// 错位——既会漏掉本该返回的行，也会让 next_cursor 变成幻觉。分页路径的范围把关
	// 完全由同一条 SQL 的 EXISTS 承担（api_releases_scope_test.go 逐页加固）。
	if !params.Paged && !a.scopeIsAll(r) && len(releases) > 0 {
		ids := make([]string, 0, len(releases))
		for _, rel := range releases {
			ids = append(ids, rel.ID)
		}
		releaseServers, rerr := a.st.ReleaseServerIDs(r.Context(), ids)
		if rerr != nil {
			a.internalError(w, r, rerr)
			return
		}
		filtered := make([]store.Release, 0, len(releases))
		for _, rel := range releases {
			if a.canAccessAnyServer(r, releaseServers[rel.ID]) {
				filtered = append(filtered, rel)
			}
		}
		releases = filtered
	}
	// 空集归因：受限账号拿到空列表时，「范围为空」与「范围里确实没有发布」在响应上
	// 必须能区分（IDE-11 归因 D1）。只有「受限范围 + 没有任何业务筛选条件」才把空集
	// 归因到范围上；调用方自己加了 app_id/status/server_id 时，空列表的解释权在调用方。
	//
	// server_id 算业务筛选（IDE-31）：带上它时不归因。理由不是省事——范围外服务器
	// 已在上面被收窄成空集且不带 empty_reason，若「范围内的服务器确实没有发布」反而
	// 带上 scope_no_match，两者就能被区分开，等于泄露了范围外服务器的存在性。两者
	// 同为空 `{data:[...]}`，前端按自己的空态文案（「这台服务器暂无发布记录」）渲染
	// 即可，不需要也不应该知道「是不是权限问题」。
	//
	// 且只对第一页归因：翻过界（offset 超出总数）得到的空页必须与「本页没有数据」
	// 一致，否则前端会把正常的最后一页误报成「授权范围内暂无发布」。
	firstPage := !params.Paged || params.Offset == 0
	if len(releases) == 0 && scopeRestricted && firstPage && filter.AppID == "" && filter.Status == "" && filter.ServerID == "" {
		_, _, meta := params.window(0)
		writeReleaseList(w, params, []store.Release{}, meta, releaseEmptyReasonScopeNoMatch)
		return
	}
	// 多取的那 1 条只用于判断 has_more，不进入响应。
	hasMore := false
	if params.Paged && len(releases) > params.Limit {
		hasMore = true
		releases = releases[:params.Limit]
	}
	meta := pageMeta{}
	if hasMore {
		// 下一页的偏移 = 本页开头 + 本页实际条数，未分页时不会走到这里。
		meta = pageMeta{HasMore: true, NextCursor: encodeCursor(params.Offset + len(releases))}
	}
	// 摘要只在本页（已经过范围过滤）的集合上计算：发布条数再多，聚合也只是一次批量查询。
	items, lerr := a.releaseListItems(r, releases)
	if lerr != nil {
		a.internalError(w, r, lerr)
		return
	}
	writeReleaseList(w, params, items, meta, "")
}

// releaseListTargetPreview 是列表里「前 N 台目标服务器」的取值上限。
//
// 已确认的展示粒度：列表给「N 台 + 前 3 个名称」可展开，全量在发布详情的 runs 里。
// 不做整表平铺——一次发 200 台会把列表响应撑大十几倍。
const releaseListTargetPreview = 3

// releaseListItem 是 GET /releases 的列表项：store.Release 的字段原样平铺（形状不变），
// runs_summary 与 targets 只是**附加**字段。
type releaseListItem struct {
	store.Release
	RunsSummary store.ReleaseRunsSummary `json:"runs_summary"`
	Targets     releaseTargetsPayload    `json:"targets"`
}

// releaseTargetsPayload 是目标服务器摘要：总数 + 前几台的 {server_id, server_name, status}。
type releaseTargetsPayload struct {
	TargetCount int                          `json:"target_count"`
	Servers     []store.ReleaseTargetPreview `json:"servers"`
}

// releaseListItems 为发布列表补上 runs_summary 与 targets。
//
// 为什么必须由后端给：列表原先只回 store.Release（不含 runs），前端只能按 runs 计数，
// 于是列表进度恒为 0/0/0，而带 runs 的详情页却是对的——同一份事实两个来源，必然对不上。
// 现在列表与详情读同一个 release_runs：四态计数与详情逐条统计完全相等。
//
// 两次批量聚合（见 store.SummarizeReleaseRuns），与列表条数无关。
//
// 范围收窄只作用于服务器**名称**：计数与详情保持一致（详情本来就返回全部 run，且
// run 里的 server_id 也不做收窄），但范围外服务器的名字一律回空串——名称会平白
// 告诉范围用户"这台机器之外还有几台属于别的组、它们叫什么"，与 server_count 的
// 范围口径保持一致。前端拿到空串时用 server_id 兜底（与服务器已删除同一种降级）。
func (a *API) releaseListItems(r *http.Request, releases []store.Release) ([]releaseListItem, error) {
	items := make([]releaseListItem, 0, len(releases))
	if len(releases) == 0 {
		return items, nil
	}
	ids := make([]string, 0, len(releases))
	for _, rel := range releases {
		ids = append(ids, rel.ID)
	}
	aggs, err := a.st.SummarizeReleaseRuns(r.Context(), ids, releaseListTargetPreview)
	if err != nil {
		return nil, err
	}
	for _, rel := range releases {
		agg := aggs[rel.ID]
		servers := make([]store.ReleaseTargetPreview, 0, len(agg.Targets))
		for _, target := range agg.Targets {
			if target.ServerName != "" && !a.canAccessServer(r, target.ServerID) {
				// 范围外：保留 ID 与状态（与详情一致），隐去名称。
				target.ServerName = ""
			}
			servers = append(servers, target)
		}
		items = append(items, releaseListItem{
			Release:     rel,
			RunsSummary: agg.Summary,
			Targets: releaseTargetsPayload{
				TargetCount: agg.TargetCount,
				Servers:     servers,
			},
		})
	}
	return items, nil
}

// 发布列表空集原因（GET /releases 的空列表语义）。
//
// 为什么需要：受限账号在「授权范围为空」和「范围内确实没有发布」两种情况下拿到的是
// 同一个 `{"data":[]}`，前端无从判断这是权限没配对还是事实如此，用户只能反复检查
// 权限配置（IDE-11 归因 D1）。空集原因让前端给出带解释的空态，而不是一片空白。
//
// 契约（附加字段，非破坏性）：仅当 `data` 为空且能归因时，响应顶层多一个
// `empty_reason` 字段；取值如下。字段缺失 = 无特殊语义（例如全局账号确实没有发布）。
const (
	// releaseEmptyReasonScopeEmpty：调用者的授权范围内一台服务器都没有
	// （分组无成员 / 角色范围为空）。前端应引导去配权限，而不是「去发一次发布」。
	releaseEmptyReasonScopeEmpty = "scope_empty"
	// releaseEmptyReasonScopeNoMatch：授权范围内有服务器，但没有发布以它们为目标。
	// 前端应提示「当前授权范围内暂无发布记录」。
	releaseEmptyReasonScopeNoMatch = "scope_no_match"
)

// writeReleaseList 输出发布列表；reason 非空时附带 empty_reason。
//
// 形状兼容：未分页仍是 `{data:[...]}`，分页仍是 `{data:[...],page:{...}}`，
// empty_reason 只是**附加**字段（既有验收依赖 data 的形状，不能改）。
func writeReleaseList(w http.ResponseWriter, params pageParams, items any, meta pageMeta, reason string) {
	if reason == "" {
		writePagedList(w, params, items, meta)
		return
	}
	if !params.Paged {
		writeJSON(w, http.StatusOK, map[string]any{"data": items, "empty_reason": reason})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items, "page": meta, "empty_reason": reason})
}

// handleCreateRelease 处理 POST /api/v1/releases：落库后立即返回，执行在后台。
func (a *API) handleCreateRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AppID       string   `json:"app_id"`
		TemplateID  string   `json:"template_id"`
		Version     string   `json:"version"`
		ArtifactID  string   `json:"artifact_id"`
		ServerIDs   []string `json:"server_ids"`
		Concurrency *int     `json:"concurrency"`
		// 灰度发布：先发 canary_count 台，观察 hold_seconds 秒后再发剩余。
		Strategy    string `json:"strategy"`
		CanaryCount int    `json:"canary_count"`
		HoldSeconds int    `json:"hold_seconds"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}

	version := strings.TrimSpace(req.Version)
	if !versionPattern.MatchString(version) {
		// 版本号白名单校验：拒绝 `; rm -rf /` 之类的注入（契约第 26 节安全红线）。
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			fmt.Sprintf("version 必须是 %d 位以内的 [A-Za-z0-9._-]", maxVersionLen))
		return
	}
	serverIDs := normalizeIDList(req.ServerIDs)
	if len(serverIDs) == 0 {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "server_ids 不能为空")
		return
	}
	if len(serverIDs) > maxBatchIDs {
		writeError(w, http.StatusBadRequest, codeInvalidArgument,
			fmt.Sprintf("一次发布最多 %d 台服务器", maxBatchIDs))
		return
	}
	if !a.requireServersInScope(w, r, serverIDs) {
		return
	}
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = store.ReleaseStrategyAll
	}
	if strategy != store.ReleaseStrategyAll && strategy != store.ReleaseStrategyCanary {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "strategy 只能是 all 或 canary")
		return
	}
	canaryCount := req.CanaryCount
	holdSeconds := req.HoldSeconds
	if strategy == store.ReleaseStrategyCanary {
		if len(serverIDs) < 2 {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "灰度发布至少需要 2 台服务器")
			return
		}
		if canaryCount < 1 || canaryCount >= len(serverIDs) {
			writeError(w, http.StatusBadRequest, codeInvalidArgument,
				fmt.Sprintf("canary_count 必须在 1-%d 之间（至少要留一台给后续批次）", len(serverIDs)-1))
			return
		}
		if holdSeconds < 0 || holdSeconds > 3600 {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "hold_seconds 必须在 0-3600 之间")
			return
		}
	} else {
		canaryCount, holdSeconds = 0, 0
	}

	concurrency := a.cfg.DeployConcurrency
	if req.Concurrency != nil {
		concurrency = *req.Concurrency
		if concurrency < 1 || concurrency > deployMaxConcurrency {
			writeError(w, http.StatusBadRequest, codeInvalidArgument,
				fmt.Sprintf("concurrency 必须在 1-%d 之间", deployMaxConcurrency))
			return
		}
	}

	ctx := r.Context()
	app, err := a.st.GetApp(ctx, strings.TrimSpace(req.AppID))
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	tmpl, err := a.resolveReleaseRecipe(ctx, app, req.TemplateID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			a.writeStoreError(w, r, err)
		} else {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		}
		return
	}
	// 脚本模式：方案内容就是更新脚本，必须是 binary 类型且非空；制品可省略。
	if app.DeployMode == store.DeployModeScript {
		if tmpl.Kind != store.TemplateKindBinary {
			writeError(w, http.StatusBadRequest, codeInvalidArgument,
				"脚本模式的方案必须是 binary 类型（内容即更新脚本）")
			return
		}
		if strings.TrimSpace(tmpl.Content) == "" {
			writeError(w, http.StatusBadRequest, codeInvalidArgument,
				"脚本模式需要填写更新脚本")
			return
		}
	}
	var artifact *store.Artifact
	if strings.TrimSpace(req.ArtifactID) != "" {
		artifact, err = a.st.GetArtifact(ctx, strings.TrimSpace(req.ArtifactID))
		if err != nil {
			a.writeStoreError(w, r, err)
			return
		}
		// builtin 通道让目标机按 URL 下载制品，因此必须配 public_url；
		// baota 通道由控制端直接读取制品字节上传到面板，不依赖目标机回连控制端。
		if artifact.Kind == store.ArtifactKindUpload && a.cfg.PublicURL == "" && app.Provider != store.AppProviderBaota {
			writeError(w, http.StatusBadRequest, codeInvalidArgument,
				"upload 制品需要配置 LEADSTACK_PUBLIC_URL（目标机需能访问控制端下载制品）")
			return
		}
	}
	// 目标服务器必须存在（原有语义），并在这里一次性做应用绑定标签的服务端校验（IDE-13）：
	// 应用未绑定标签时 unmatchedAppTagTargets 恒返回空，存量行为零变更。
	targets, terr := a.loadTargetServers(ctx, serverIDs)
	if terr != nil {
		a.writeStoreError(w, r, terr)
		return
	}
	if mismatched := unmatchedAppTagTargets(app, targets); len(mismatched) > 0 {
		writeAppTagTargetMismatch(w, app, mismatched)
		return
	}

	createdBy := ""
	if claims, ok := auth.ClaimsFromRequest(r); ok {
		createdBy = claims.Username
	}
	releaseID := uuid.NewString()
	release := &store.Release{
		ID:    releaseID,
		AppID: app.ID,
		// 创建响应也带 app_name/app_slug，与 GET /releases 的列一致：前端拿到 201 后
		// 直接渲染标题，不必再为这一条去查 /apps。
		AppName:          app.Name,
		AppSlug:          app.Slug,
		TemplateID:       tmpl.ID,
		Version:          version,
		TemplateSnapshot: tmpl.Content, // 冻结快照：模板后续修改不影响本次发布
		Status:           store.ReleaseStatusPending,
		CreatedAt:        a.nowMS(),
		Concurrency:      concurrency,
		Strategy:         strategy,
		CanaryCount:      canaryCount,
		HoldSeconds:      holdSeconds,
	}
	if artifact != nil {
		release.ArtifactID = &artifact.ID
	}
	if createdBy != "" {
		release.CreatedBy = &createdBy
	}

	runs := make([]store.ReleaseRun, 0, len(serverIDs))
	briefs := make([]releaseRunBrief, 0, len(serverIDs))
	for _, serverID := range serverIDs {
		runs = append(runs, store.ReleaseRun{
			ID: uuid.NewString(), ReleaseID: releaseID, ServerID: serverID,
			Status: store.ReleaseStatusPending,
		})
		briefs = append(briefs, releaseRunBrief{ServerID: serverID, Status: store.ReleaseStatusPending})
	}
	if err := a.st.CreateRelease(ctx, release, runs); err != nil {
		a.writeStoreError(w, r, err)
		return
	}

	a.logger.Info("创建发布",
		"release_id", releaseID, "app", app.Slug, "version", version,
		"servers", len(serverIDs), "concurrency", concurrency)

	// 异步执行：立即返回，前端轮询进度。
	if a.deploy != nil {
		go a.deploy.Start(releaseID)
	} else {
		a.logger.Warn("发布编排器未装配，发布将保持 pending", "release_id", releaseID)
	}

	writeData(w, http.StatusCreated, createReleaseResponse{Release: *release, Runs: briefs})
}

// handleGetRelease 处理 GET /api/v1/releases/{id}。
func (a *API) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	if !writeNotFoundIfInvisible(w, a.releaseVisible(r, release.ID)) {
		return
	}
	runs, err := a.st.ListReleaseRuns(r.Context(), release.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.ReleaseRun{}
	}
	writeData(w, http.StatusOK, releaseDetailPayload{Release: *release, Runs: runs})
}

// handleListReleaseRuns 处理 GET /api/v1/releases/{id}/runs。
func (a *API) handleListReleaseRuns(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	runs, err := a.st.ListReleaseRuns(r.Context(), release.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.ReleaseRun{}
	}
	writeData(w, http.StatusOK, map[string]any{"runs": runs})
}

// handleReleaseLogs 处理 GET /api/v1/releases/{id}/runs/{serverID}/logs?after_seq=。
func (a *API) handleReleaseLogs(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	serverID := chi.URLParam(r, "serverID")
	if serverID == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少服务器 ID")
		return
	}
	afterSeq, err := parseQueryInt(r, "after_seq", 0)
	if err != nil || afterSeq < 0 {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "after_seq 必须是非负整数")
		return
	}
	limit := releaseLogsDefault
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		v, perr := strconv.Atoi(raw)
		if perr != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "limit 必须是正整数")
			return
		}
		if v > releaseLogsMax {
			v = releaseLogsMax
		}
		limit = v
	}

	run, err := a.st.GetReleaseRun(r.Context(), release.ID, serverID)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	logs, err := a.st.ListReleaseLogs(r.Context(), run.ID, afterSeq, limit)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if logs == nil {
		logs = []store.ReleaseLog{}
	}
	writeData(w, http.StatusOK, releaseLogsPayload{Logs: logs})
}

// handleRetryRelease 处理 POST /api/v1/releases/{id}/retry：只重跑 failed 的服务器。
func (a *API) handleRetryRelease(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	if !writeNotFoundIfInvisible(w, a.releaseVisible(r, release.ID)) {
		return
	}
	var req struct {
		ServerIDs       []string `json:"server_ids"`
		TargetReleaseID string   `json:"target_release_id"`
	}
	if r.ContentLength > 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
			return
		}
	}
	if a.deploy == nil {
		writeError(w, http.StatusServiceUnavailable, codeInternal, "发布编排器未启用")
		return
	}
	serverIDs := normalizeIDList(req.ServerIDs)
	explicitTargets := len(serverIDs) > 0
	if !a.scopeIsAll(r) {
		if len(serverIDs) > 0 {
			if !a.requireServersInScope(w, r, serverIDs) {
				return
			}
		} else {
			ids, serr := a.releaseServerIDs(r, release.ID)
			if serr != nil {
				a.internalError(w, r, serr)
				return
			}
			serverIDs = ids
		}
	}
	if !a.enforceAppTagTargets(w, r, release.AppID, serverIDs, explicitTargets) {
		return
	}
	n, err := a.deploy.Retry(release.ID, serverIDs)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("重试发布", "release_id", release.ID, "retried", n)
	a.writeReleaseActionResult(w, r, release.ID, map[string]any{"retried": n})
}

// handleRollbackRelease 处理 POST /api/v1/releases/{id}/rollback。
func (a *API) handleRollbackRelease(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	if !writeNotFoundIfInvisible(w, a.releaseVisible(r, release.ID)) {
		return
	}
	var req struct {
		ServerIDs       []string `json:"server_ids"`
		TargetReleaseID string   `json:"target_release_id"`
	}
	if r.ContentLength > 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
			return
		}
	}
	if a.deploy == nil {
		writeError(w, http.StatusServiceUnavailable, codeInternal, "发布编排器未启用")
		return
	}
	rollbackIDs := normalizeIDList(req.ServerIDs)
	explicitTargets := len(rollbackIDs) > 0
	if !a.scopeIsAll(r) {
		if len(rollbackIDs) > 0 {
			if !a.requireServersInScope(w, r, rollbackIDs) {
				return
			}
		} else {
			ids, serr := a.releaseServerIDs(r, release.ID)
			if serr != nil {
				a.internalError(w, r, serr)
				return
			}
			rollbackIDs = ids
		}
	}
	if !a.enforceAppTagTargets(w, r, release.AppID, rollbackIDs, explicitTargets) {
		return
	}
	if target := strings.TrimSpace(req.TargetReleaseID); target != "" {
		roller, ok := a.deploy.(rollbackToRunner)
		if !ok {
			writeError(w, http.StatusNotImplemented, codeInternal, "发布编排器不支持回滚到指定版本")
			return
		}
		res, rerr := roller.RollbackTo(release.ID, target, rollbackIDs)
		if rerr != nil {
			// 请求级错误（目标版本不存在 404 / 不属于本应用 / 未成功 / script 模式 / 全跳过）带状态码；
			// 其余是存储或编排器故障，沿用「业务拒绝一律 400」的既有约定，避免把原因藏进 500。
			var typed *rollbackToError
			if errors.As(rerr, &typed) {
				writeError(w, typed.Status, typed.Code, typed.Message)
				return
			}
			writeError(w, http.StatusBadRequest, codeInvalidArgument, rerr.Error())
			return
		}
		a.logger.Info("回滚到指定版本", "release_id", release.ID, "target_release_id", target,
			"rolled_back", res.RolledBack, "skipped", len(res.Skipped), "failed", len(res.Failed))
		a.writeReleaseActionResult(w, r, release.ID, map[string]any{
			"rolled_back":       res.RolledBack,
			"target_release_id": target,
			// skipped/failed 始终出现（空数组也行）：前端据此解释「为什么有的服务器没回滚」（A10）。
			"skipped": res.Skipped,
			"failed":  res.Failed,
		})
		return
	}
	n, err := a.deploy.Rollback(release.ID, rollbackIDs)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	a.logger.Info("回滚发布", "release_id", release.ID, "rolled_back", n)
	a.writeReleaseActionResult(w, r, release.ID, map[string]any{"rolled_back": n})
}

// handleCancelRelease 处理 POST /api/v1/releases/{id}/cancel。
func (a *API) handleCancelRelease(w http.ResponseWriter, r *http.Request) {
	release, err := a.loadRelease(w, r)
	if err != nil {
		return
	}
	if !writeNotFoundIfInvisible(w, a.releaseVisible(r, release.ID)) {
		return
	}
	var req struct {
		ServerIDs []string `json:"server_ids"`
	}
	if r.ContentLength > 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
			return
		}
	}
	serverIDs := normalizeIDList(req.ServerIDs)
	canceled := 0
	if a.deploy != nil {
		canceled, err = a.deploy.Cancel(release.ID, serverIDs)
		if err != nil {
			a.writeStoreError(w, r, err)
			return
		}
	} else {
		n, cerr := a.st.CancelPendingRuns(r.Context(), release.ID, serverIDs, a.nowMS())
		if cerr != nil {
			a.internalError(w, r, cerr)
			return
		}
		canceled = n
	}
	a.logger.Info("取消发布", "release_id", release.ID, "canceled", canceled)
	a.writeReleaseActionResult(w, r, release.ID, map[string]any{"canceled": canceled})
}

// writeReleaseActionResult 统一返回「动作结果 + 最新发布与 run 状态」。
func (a *API) writeReleaseActionResult(w http.ResponseWriter, r *http.Request, releaseID string, extra map[string]any) {
	release, err := a.st.GetRelease(r.Context(), releaseID)
	if err != nil {
		a.writeStoreError(w, r, err)
		return
	}
	runs, err := a.st.ListReleaseRuns(r.Context(), releaseID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.ReleaseRun{}
	}
	payload := map[string]any{"release": release, "runs": runs}
	for key, value := range extra {
		payload[key] = value
	}
	writeData(w, http.StatusOK, payload)
}

// loadRelease 读取路径上的发布。
func (a *API) loadRelease(w http.ResponseWriter, r *http.Request) (*store.Release, error) {
	id := chi.URLParam(r, "releaseID")
	if id == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "缺少发布 ID")
		return nil, errors.New("缺少发布 ID")
	}
	release, err := a.st.GetRelease(r.Context(), id)
	if err != nil {
		a.writeStoreError(w, r, err)
		return nil, err
	}
	return release, nil
}

// deployRender 是 deploy.Render 的间接调用点（便于测试替换；渲染**不执行**任何命令）。
var deployRender = deploy.Render

// releaseVisible 判断发布是否与调用者资源范围有交集；全局范围恒 true。
func (a *API) releaseVisible(r *http.Request, releaseID string) bool {
	if a.scopeIsAll(r) {
		return true
	}
	servers, err := a.st.ReleaseServerIDs(r.Context(), []string{releaseID})
	if err != nil {
		a.logger.Warn("查询发布目标服务器失败", "release_id", releaseID, "err", err)
		return false
	}
	return a.canAccessAnyServer(r, servers[releaseID])
}

// releaseServerIDs 返回该发布中属于调用者范围的服务器 ID 列表。
func (a *API) releaseServerIDs(r *http.Request, releaseID string) ([]string, error) {
	servers, err := a.st.ReleaseServerIDs(r.Context(), []string{releaseID})
	if err != nil {
		return nil, err
	}
	return a.filterServerIDsByScope(r, servers[releaseID]), nil
}
