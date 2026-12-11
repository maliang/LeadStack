package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ------------------------------------------------ 应用 ------------------------------------------------

// CreateApp 创建应用；slug 重复返回 ErrConflict。
func (s *Store) CreateApp(ctx context.Context, app *App) error {
	if app == nil {
		return errors.New("创建应用: 参数为空")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO apps (id, name, slug, root, description, created_at, provider, site_name, site_port, site_type, healthcheck_path,
		                   deploy_mode, target_dir, restart_cmd, init_script, env_json, keep_paths, healthcheck_port, rollback_script,
		                   deploy_script, deploy_template_kind, deploy_template_content, server_tags,
		                   healthcheck_probe, healthcheck_probe_host)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		app.ID, app.Name, app.Slug, nullableStr(app.Root), nullableStr(app.Description), app.CreatedAt,
		defaultProvider(app.Provider), nullableStr(app.SiteName), nullableIntFromPtr(app.SitePort),
		nullableStr(app.SiteType), nullableStr(app.HealthcheckPath),
		defaultDeployMode(app.DeployMode), nullableStr(app.TargetDir), nullableStr(app.RestartCmd),
		nullableStr(app.InitScript), nullableStr(app.EnvJSON), nullableStr(app.KeepPaths),
		nullableIntFromPtr(app.HealthcheckPort), nullableStr(app.RollbackScript),
		nullableStr(app.DeployScript), nullableStr(app.DeployTemplateKind), nullableStr(app.DeployTemplateContent),
		encodeTagsJSON(app.ServerTags),
		defaultHealthProbe(app.HealthcheckProbe), nullableStr(app.HealthcheckProbeHost))
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("应用 %s 已存在（slug 必须唯一）: %w", app.Slug, ErrConflict)
		}
		return fmt.Errorf("创建应用 %s: %w", app.Slug, err)
	}
	return nil
}

// appColumns 是应用查询的列清单，**顺序与 scanApp 的扫描顺序严格一致**。
//
// 收敛成一份而不是三个查询各写一遍：加列时只改这里，避免「列表改了、详情忘了」。
const appColumns = `id, name, slug, root, description, created_at, provider, site_name, site_port, site_type, healthcheck_path,
	deploy_mode, target_dir, restart_cmd, init_script, env_json, keep_paths, healthcheck_port, rollback_script, deploy_script, deploy_template_kind, deploy_template_content,
	server_tags, healthcheck_probe, healthcheck_probe_host`

// GetApp 按 ID 查询应用。
func (s *Store) GetApp(ctx context.Context, id string) (*App, error) {
	return scanApp(s.db.QueryRowContext(ctx,
		`SELECT `+appColumns+` FROM apps WHERE id = ?`, id))
}

// GetAppBySlug 按 slug 查询应用。
func (s *Store) GetAppBySlug(ctx context.Context, slug string) (*App, error) {
	return scanApp(s.db.QueryRowContext(ctx,
		`SELECT `+appColumns+` FROM apps WHERE slug = ?`, slug))
}

// ListApps 返回全部应用（按创建时间倒序）。
func (s *Store) ListApps(ctx context.Context) ([]App, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+appColumns+` FROM apps ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("查询应用列表: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]App, 0, 8)
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *app)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历应用列表: %w", err)
	}
	return out, nil
}

// UpdateApp 更新应用的名称/根目录/描述与目标服务器标签（nil 表示不改）。
// serverTags 非 nil 时整体覆盖（空切片 = 清空绑定，回退为全量发布范围）。
func (s *Store) UpdateApp(ctx context.Context, id string, name, root, description *string, serverTags *[]string) (*App, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sets := make([]string, 0, 4)
		args := make([]any, 0, 5)
		if name != nil {
			sets = append(sets, "name = ?")
			args = append(args, *name)
		}
		if root != nil {
			sets = append(sets, "root = ?")
			args = append(args, nullableStr(emptyToNil(*root)))
		}
		if description != nil {
			sets = append(sets, "description = ?")
			args = append(args, nullableStr(emptyToNil(*description)))
		}
		if serverTags != nil {
			sets = append(sets, "server_tags = ?")
			args = append(args, encodeTagsJSON(*serverTags))
		}
		if len(sets) == 0 {
			return nil
		}
		query := `UPDATE apps SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("更新应用 %s: %w", id, err)
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("确认应用 %s 是否存在: %w", id, err)
		}
		if exists == 0 {
			return fmt.Errorf("更新应用 %s: %w", id, ErrNotFound)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetApp(ctx, id)
}

// DeleteApp 删除应用；已有发布记录时返回 ErrConflict（409）。
func (s *Store) DeleteApp(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var releases int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM releases WHERE app_id = ?`, id).Scan(&releases); err != nil {
			return fmt.Errorf("统计应用 %s 的发布记录: %w", id, err)
		}
		if releases > 0 {
			return fmt.Errorf("应用 %s 仍有 %d 条发布记录，禁止删除: %w", id, releases, ErrConflict)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM apps WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("删除应用 %s: %w", id, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("删除应用 %s 后读取影响行数: %w", id, err)
		}
		if affected == 0 {
			return fmt.Errorf("删除应用 %s: %w", id, ErrNotFound)
		}
		return nil
	})
}

// CountAppReleases 统计应用的发布数量。
func (s *Store) CountAppReleases(ctx context.Context, appID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM releases WHERE app_id = ?`, appID).Scan(&n); err != nil {
		return 0, fmt.Errorf("统计应用 %s 的发布数: %w", appID, err)
	}
	return n, nil
}

// AppDeploySummary 是一个应用的部署摘要：发布数 + 最新一次发布。
//
// 单独成类型是为了让应用列表只做一次批量计算，而不是「每个应用查两遍」（N+1）——
// 应用列表本来就要长期展示这两项，逐行查询会随应用数量线性放大。
type AppDeploySummary struct {
	ReleaseCount int
	// LastRelease 为该应用最新一次发布（按 created_at DESC, id DESC）；无发布时为 nil。
	LastRelease *Release
}

// ListAppDeploySummaries 批量返回多个应用的发布数与最新一次发布。
//
// 无论 appIDs 有多少个，都只发两条查询（一次聚合计数 + 一次「每个应用最新一条」），
// 所以应用列表的查询次数是常数，不随应用数量增长。
// 无发布的应用也会得到零值条目（ReleaseCount=0、LastRelease=nil），
// 调用方不需要再区分「没有这个 key」与「没有发布」。
func (s *Store) ListAppDeploySummaries(ctx context.Context, appIDs []string) (map[string]AppDeploySummary, error) {
	out := make(map[string]AppDeploySummary, len(appIDs))
	ids := uniqueNonEmptyIDs(appIDs)
	if len(ids) == 0 {
		return out, nil
	}
	args := idArgs(ids)
	ph := placeholders(len(ids))

	// 一次聚合出所有应用的发布数（GROUP BY app_id）。
	counts := make(map[string]int, len(ids))
	rows, err := s.db.QueryContext(ctx,
		`SELECT app_id, COUNT(*) FROM releases WHERE app_id IN (`+ph+`) GROUP BY app_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("统计应用发布数: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var appID string
		var n int
		if err := rows.Scan(&appID, &n); err != nil {
			return nil, fmt.Errorf("扫描应用发布数: %w", err)
		}
		counts[appID] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历应用发布数: %w", err)
	}
	for _, id := range ids {
		out[id] = AppDeploySummary{ReleaseCount: counts[id]}
	}

	// 一次取回每个应用的最新一条发布：相关子查询按 (created_at DESC, id DESC) 取首行，
	// 与列表排序口径一致，避免「列表按时间倒序、最新发布却是另一条」的自相矛盾。
	latestRows, err := s.db.QueryContext(ctx,
		`SELECT `+releaseColumns+releaseFrom+`
		  WHERE releases.app_id IN (`+ph+`)
		    AND releases.id = (SELECT r2.id FROM releases r2
		                        WHERE r2.app_id = releases.app_id
		                        ORDER BY r2.created_at DESC, r2.id DESC LIMIT 1)`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询应用最新发布: %w", err)
	}
	defer func() { _ = latestRows.Close() }()
	for latestRows.Next() {
		rel, err := scanRelease(latestRows)
		if err != nil {
			return nil, err
		}
		summary := out[rel.AppID]
		summary.LastRelease = rel
		out[rel.AppID] = summary
	}
	if err := latestRows.Err(); err != nil {
		return nil, fmt.Errorf("遍历应用最新发布: %w", err)
	}
	return out, nil
}

// uniqueNonEmptyIDs 去重并丢弃空 ID，保持入参顺序（批量查询的 IN 参数）。
func uniqueNonEmptyIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, id := range in {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// idArgs 把 ID 列表转成 SQL 参数切片。
func idArgs(ids []string) []any {
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

// scanApp 把一行映射为 App。
func scanApp(row interface{ Scan(...any) error }) (*App, error) {
	var (
		app                                                     App
		root, desc                                              sql.NullString
		provider                                                sql.NullString
		siteName                                                sql.NullString
		sitePort                                                sql.NullInt64
		siteType                                                sql.NullString
		health                                                  sql.NullString
		deployMode                                              sql.NullString
		targetDir                                               sql.NullString
		restartCmd                                              sql.NullString
		initScript                                              sql.NullString
		envJSON                                                 sql.NullString
		keepPaths                                               sql.NullString
		healthPort                                              sql.NullInt64
		rbScript                                                sql.NullString
		deployScript, deployTemplateKind, deployTemplateContent sql.NullString
		serverTagsJSON                                          sql.NullString
		healthProbe, healthProbeHost                            sql.NullString
	)
	err := row.Scan(&app.ID, &app.Name, &app.Slug, &root, &desc, &app.CreatedAt,
		&provider, &siteName, &sitePort, &siteType, &health,
		&deployMode, &targetDir, &restartCmd, &initScript, &envJSON, &keepPaths, &healthPort, &rbScript,
		&deployScript, &deployTemplateKind, &deployTemplateContent, &serverTagsJSON,
		&healthProbe, &healthProbeHost)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("查询应用: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("扫描应用: %w", err)
	}
	app.Root = strPtr(root)
	app.Description = strPtr(desc)
	app.Provider = strings.TrimSpace(provider.String)
	if app.Provider == "" {
		app.Provider = AppProviderBuiltin
	}
	app.SiteName = strPtr(siteName)
	if sitePort.Valid {
		v := int(sitePort.Int64)
		app.SitePort = &v
	}
	app.SiteType = strPtr(siteType)
	app.HealthcheckPath = strPtr(health)
	app.DeployMode = strings.TrimSpace(deployMode.String)
	if app.DeployMode == "" {
		app.DeployMode = DeployModeRelease
	}
	app.TargetDir = strPtr(targetDir)
	app.RestartCmd = strPtr(restartCmd)
	app.InitScript = strPtr(initScript)
	app.EnvJSON = strPtr(envJSON)
	app.KeepPaths = strPtr(keepPaths)
	if healthPort.Valid {
		v := int(healthPort.Int64)
		app.HealthcheckPort = &v
	}
	app.RollbackScript = strPtr(rbScript)
	app.DeployScript = strPtr(deployScript)
	app.DeployTemplateKind = strPtr(deployTemplateKind)
	app.DeployTemplateContent = strPtr(deployTemplateContent)
	// server_tags：NULL/空串/非法 JSON 一律按空数组处理（不因脏数据 500），
	// 并保证是空切片而不是 nil，让 API 恒返回 [] 而不是 null。
	app.ServerTags = parseTagsJSON(serverTagsJSON.String)
	if app.ServerTags == nil {
		app.ServerTags = []string{}
	}
	app.HealthcheckProbe = defaultHealthProbe(healthProbe.String)
	app.HealthcheckProbeHost = strPtr(healthProbeHost)
	return &app, nil
}

// encodeTagsJSON 把标签切片序列化为库里的 JSON 文本；空值统一写 '[]'。
func encodeTagsJSON(tags []string) string {
	if len(tags) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(tags)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// 应用部署方式：builtin（SSH/agent 执行 shell 计划）与 baota（宝塔面板 API）。
const (
	AppProviderBuiltin = "builtin"
	AppProviderBaota   = "baota"
)

// 部署模式：release（默认，releases/<id> + current 原子切换）与 inplace（接管既有目录）。
const (
	DeployModeRelease = "release"
	DeployModeInplace = "inplace"
	DeployModeScript  = "script"
)

// defaultDeployMode 把空值归一为 release。
func defaultDeployMode(m string) string {
	if v := strings.TrimSpace(m); v != "" {
		return v
	}
	return DeployModeRelease
}

// defaultProvider 把空值归一为 builtin。
func defaultProvider(p string) string {
	if v := strings.TrimSpace(p); v != "" {
		return v
	}
	return AppProviderBuiltin
}

// 健康检查探测位置（迁移 0021）。
const (
	// HealthProbeServer 用服务器接入地址探测（默认，与迁移前行为一致）。
	HealthProbeServer = "server"
	// HealthProbeLoopback 在目标机上探测 127.0.0.1。
	HealthProbeLoopback = "loopback"
	// HealthProbeCustom 在目标机上探测 healthcheck_probe_host。
	HealthProbeCustom = "custom"
)

// defaultHealthProbe 把空值归一为 server（迁移的列默认值，读取旧数据也走这里）。
func defaultHealthProbe(p string) string {
	if v := strings.TrimSpace(p); v != "" {
		return v
	}
	return HealthProbeServer
}

// LatestReleaseServerHosts 返回应用最近一次发布的目标服务器地址（去重、按 host 升序）。
//
// 供 GET /apps/{id} 展示「服务器地址」探测位置的生效地址：应用本身不绑定服务器，
// 目标机是在创建发布时选的，所以只能从最近一次发布反推。从未发布过返回空切片。
func (s *Store) LatestReleaseServerHosts(ctx context.Context, appID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT srv.host
		  FROM release_runs rr
		  JOIN releases rel ON rel.id = rr.release_id
		  JOIN servers  srv ON srv.id = rr.server_id
		 WHERE rel.app_id = ?
		   AND rel.id = (SELECT id FROM releases WHERE app_id = ? ORDER BY created_at DESC, id DESC LIMIT 1)
		 ORDER BY srv.host ASC`, appID, appID)
	if err != nil {
		return nil, fmt.Errorf("查询应用 %s 的发布目标主机: %w", appID, err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]string, 0, 4)
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, fmt.Errorf("扫描应用 %s 的发布目标主机: %w", appID, err)
		}
		out = append(out, host)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历应用 %s 的发布目标主机: %w", appID, err)
	}
	return out, nil
}

// nullableIntFromPtr 把 *int 转成可空 sql 值。
func nullableIntFromPtr(p *int) *int64 {
	if p == nil {
		return nil
	}
	v := int64(*p)
	return &v
}

// UpdateAppSite 更新应用的部署方式与面板站点配置（PATCH 语义，nil 表示不改）。
func (s *Store) UpdateAppSite(ctx context.Context, id string, provider, siteName, siteType, healthcheckPath *string, sitePort *int) error {
	sets := make([]string, 0, 6)
	args := make([]any, 0, 7)
	if provider != nil {
		sets = append(sets, "provider = ?")
		args = append(args, defaultProvider(*provider))
	}
	if siteName != nil {
		sets = append(sets, "site_name = ?")
		args = append(args, nullableStr(emptyToNil(*siteName)))
	}
	if sitePort != nil {
		sets = append(sets, "site_port = ?")
		// 0 是历史契约里的「清除」：统一落 NULL，避免读回时显示 0。
		if *sitePort == 0 {
			args = append(args, nil)
		} else {
			args = append(args, *sitePort)
		}
	}
	if siteType != nil {
		sets = append(sets, "site_type = ?")
		args = append(args, nullableStr(emptyToNil(*siteType)))
	}
	if healthcheckPath != nil {
		sets = append(sets, "healthcheck_path = ?")
		args = append(args, nullableStr(emptyToNil(*healthcheckPath)))
	}
	if len(sets) == 0 {
		return nil
	}
	query := `UPDATE apps SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("更新应用 %s 部署配置: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新应用 %s 后读取影响行数: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("更新应用 %s: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateAppProbe 更新健康检查探测位置（迁移 0021 的两列）。
//
// nil 表示不改；要清空就往传入的空串里写——probe 清空回到 server（列默认值），
// probeHost 清空落 NULL。不做业务校验（主机格式与「custom 必须有主机」在 API 层）。
func (s *Store) UpdateAppProbe(ctx context.Context, id string, probe, probeHost *string) error {
	sets := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if probe != nil {
		sets = append(sets, "healthcheck_probe = ?")
		args = append(args, defaultHealthProbe(*probe))
	}
	if probeHost != nil {
		sets = append(sets, "healthcheck_probe_host = ?")
		args = append(args, nullableStr(emptyToNil(*probeHost)))
	}
	if len(sets) == 0 {
		return nil
	}
	query := `UPDATE apps SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("更新应用 %s 探测位置: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新应用 %s 后读取影响行数: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("更新应用 %s: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateAppDeploy 更新部署 v2 字段（PATCH 语义，nil 表示不改）。
func (s *Store) UpdateAppDeploy(ctx context.Context, id string,
	deployMode, targetDir, restartCmd, initScript, envJSON, keepPaths, rollbackScript *string, healthPort *int) error {
	sets := make([]string, 0, 7)
	args := make([]any, 0, 8)
	add := func(col string, v any) { sets = append(sets, col+" = ?"); args = append(args, v) }
	if deployMode != nil {
		add("deploy_mode", defaultDeployMode(*deployMode))
	}
	if targetDir != nil {
		add("target_dir", nullableStr(emptyToNil(*targetDir)))
	}
	if restartCmd != nil {
		add("restart_cmd", nullableStr(emptyToNil(*restartCmd)))
	}
	if initScript != nil {
		add("init_script", nullableStr(emptyToNil(*initScript)))
	}
	if envJSON != nil {
		add("env_json", nullableStr(emptyToNil(*envJSON)))
	}
	if keepPaths != nil {
		add("keep_paths", nullableStr(emptyToNil(*keepPaths)))
	}
	if rollbackScript != nil {
		add("rollback_script", nullableStr(emptyToNil(*rollbackScript)))
	}
	if healthPort != nil {
		// 0 是历史契约里的「清空」：写 NULL，而不是把 0 落库（IDE-7：读回会显示 0 而不是空）。
		if *healthPort == 0 {
			add("healthcheck_port", nil)
		} else {
			add("healthcheck_port", *healthPort)
		}
	}
	if len(sets) == 0 {
		return nil
	}
	query := `UPDATE apps SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("更新应用 %s 部署参数: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新应用 %s 后读取影响行数: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("更新应用 %s: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateAppRecipe 更新应用内联部署方案（PATCH 语义，nil 表示不改）。
func (s *Store) UpdateAppRecipe(ctx context.Context, id string, script, kind, content *string) error {
	sets := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if script != nil {
		sets = append(sets, "deploy_script = ?")
		args = append(args, nullableStr(emptyToNil(*script)))
	}
	if kind != nil {
		sets = append(sets, "deploy_template_kind = ?")
		args = append(args, nullableStr(emptyToNil(*kind)))
	}
	if content != nil {
		sets = append(sets, "deploy_template_content = ?")
		args = append(args, nullableStr(emptyToNil(*content)))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, `UPDATE apps SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return fmt.Errorf("更新应用 %s 部署方案: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新应用 %s 部署方案后读取影响行数: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("更新应用 %s: %w", id, ErrNotFound)
	}
	return nil
}

// ------------------------------------------------ 模板 ------------------------------------------------

// CreateDeployTemplate 创建部署模板。
func (s *Store) CreateDeployTemplate(ctx context.Context, t *DeployTemplate) error {
	if t == nil {
		return errors.New("创建模板: 参数为空")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO deploy_templates (id, name, kind, content, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Kind, t.Content, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return fmt.Errorf("创建模板 %s: %w", t.Name, err)
	}
	return nil
}

// GetDeployTemplate 按 ID 查询模板。
func (s *Store) GetDeployTemplate(ctx context.Context, id string) (*DeployTemplate, error) {
	return scanTemplate(s.db.QueryRowContext(ctx,
		`SELECT id, name, kind, content, created_at, updated_at FROM deploy_templates WHERE id = ?`, id))
}

// ListDeployTemplates 返回全部模板（按更新时间倒序）。
func (s *Store) ListDeployTemplates(ctx context.Context) ([]DeployTemplate, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, kind, content, created_at, updated_at FROM deploy_templates
		  ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("查询模板列表: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]DeployTemplate, 0, 8)
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历模板列表: %w", err)
	}
	return out, nil
}

// UpdateDeployTemplate 更新模板的名称/类型/内容（nil 表示不改）。
//
// 已发布的历史快照存在 releases.template_snapshot 里，不受这里的修改影响。
func (s *Store) UpdateDeployTemplate(ctx context.Context, id string, name, kind, content *string, nowMS int64) (*DeployTemplate, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		sets := make([]string, 0, 4)
		args := make([]any, 0, 5)
		if name != nil {
			sets = append(sets, "name = ?")
			args = append(args, *name)
		}
		if kind != nil {
			sets = append(sets, "kind = ?")
			args = append(args, *kind)
		}
		if content != nil {
			sets = append(sets, "content = ?")
			args = append(args, *content)
		}
		if len(sets) == 0 {
			return nil
		}
		sets = append(sets, "updated_at = ?")
		args = append(args, nowMS)
		query := `UPDATE deploy_templates SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("更新模板 %s: %w", id, err)
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM deploy_templates WHERE id = ?`, id).Scan(&exists); err != nil {
			return fmt.Errorf("确认模板 %s 是否存在: %w", id, err)
		}
		if exists == 0 {
			return fmt.Errorf("更新模板 %s: %w", id, ErrNotFound)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetDeployTemplate(ctx, id)
}

// DeleteDeployTemplate 删除模板（历史快照保留在 releases 里）。
func (s *Store) DeleteDeployTemplate(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM deploy_templates WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除模板 %s: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除模板 %s 后读取影响行数: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("删除模板 %s: %w", id, ErrNotFound)
	}
	return nil
}

// scanTemplate 把一行映射为 DeployTemplate。
func scanTemplate(row interface{ Scan(...any) error }) (*DeployTemplate, error) {
	var t DeployTemplate
	err := row.Scan(&t.ID, &t.Name, &t.Kind, &t.Content, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("查询模板: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("扫描模板: %w", err)
	}
	return &t, nil
}

// ------------------------------------------------ 制品 ------------------------------------------------

// CreateArtifact 登记一个制品。
func (s *Store) CreateArtifact(ctx context.Context, a *Artifact) error {
	if a == nil {
		return errors.New("创建制品: 参数为空")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO artifacts (id, kind, location, sha256, size_bytes, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		a.ID, a.Kind, a.Location, nullableStr(a.SHA256), a.SizeBytes, a.CreatedAt)
	if err != nil {
		return fmt.Errorf("创建制品 %s: %w", a.ID, err)
	}
	return nil
}

// GetArtifact 按 ID 查询制品。
func (s *Store) GetArtifact(ctx context.Context, id string) (*Artifact, error) {
	var (
		a   Artifact
		sha sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, kind, location, sha256, size_bytes, created_at FROM artifacts WHERE id = ?`, id).
		Scan(&a.ID, &a.Kind, &a.Location, &sha, &a.SizeBytes, &a.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("查询制品: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("扫描制品: %w", err)
	}
	a.SHA256 = strPtr(sha)
	return &a, nil
}

// ------------------------------------------------ 发布 ------------------------------------------------

// CreateRelease 在一个事务里写入发布记录与各服务器的 run。
func (s *Store) CreateRelease(ctx context.Context, rel *Release, runs []ReleaseRun) error {
	if rel == nil {
		return errors.New("创建发布: 参数为空")
	}
	if len(runs) == 0 {
		return errors.New("创建发布: 目标服务器不能为空")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO releases (id, app_id, template_id, version, artifact_id, template_snapshot,
			                       status, created_by, created_at, started_at, finished_at, concurrency,
			                       strategy, canary_count, hold_seconds)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?)`,
			rel.ID, rel.AppID, rel.TemplateID, rel.Version, nullableStr(rel.ArtifactID),
			rel.TemplateSnapshot, rel.Status, nullableStr(rel.CreatedBy), rel.CreatedAt, rel.Concurrency,
			defaultReleaseStrategy(rel.Strategy), rel.CanaryCount, rel.HoldSeconds); err != nil {
			return fmt.Errorf("创建发布 %s: %w", rel.ID, err)
		}
		for _, run := range runs {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO release_runs (id, release_id, server_id, status, prev_release_id)
				 VALUES (?, ?, ?, ?, ?)`,
				run.ID, run.ReleaseID, run.ServerID, run.Status, nullableStr(run.PrevReleaseID)); err != nil {
				return fmt.Errorf("创建发布任务 %s/%s: %w", rel.ID, run.ServerID, err)
			}
		}
		return nil
	})
}

// GetRelease 按 ID 查询发布。
func (s *Store) GetRelease(ctx context.Context, id string) (*Release, error) {
	return scanRelease(s.db.QueryRowContext(ctx,
		`SELECT `+releaseColumns+releaseFrom+` WHERE releases.id = ?`, id))
}

// releaseColumns 是 releases 表的固定列顺序（含 join 出来的应用名/slug）。
// 列全部带表前缀：join apps 后裸 `id` 会有歧义（两个表都有 id）。
const releaseColumns = `releases.id, releases.app_id, releases.template_id, releases.version, releases.artifact_id,
	releases.template_snapshot, releases.status, releases.created_by, releases.created_at, releases.started_at,
	releases.finished_at, releases.concurrency, releases.strategy, releases.canary_count, releases.hold_seconds,
	apps.name AS app_name, apps.slug AS app_slug`

// releaseFrom 是发布查询的 FROM 子句。LEFT JOIN 是刻意的：应用被删后历史发布仍要能
// 查出来（DELETE /apps 在有发布时返回 409，但库层/运维直删仍可能留下孤儿行），
// 此时 app_name/app_slug 为 NULL，scanRelease 归一为空串而不是让整页 500。
const releaseFrom = ` FROM releases LEFT JOIN apps ON apps.id = releases.app_id`

// 发布策略常量。
const (
	ReleaseStrategyAll    = "all"
	ReleaseStrategyCanary = "canary"
)

// defaultReleaseStrategy 把空值归一为 all。
func defaultReleaseStrategy(v string) string {
	if strings.TrimSpace(v) == "" {
		return ReleaseStrategyAll
	}
	return strings.TrimSpace(v)
}

// ReleaseFilter 是发布列表的过滤条件。
type ReleaseFilter struct {
	AppID  string
	Status string
	Limit  int
	// Offset 跳过前 N 条（分页偏移）。分页必须由 SQL 做：先由 WHERE 把范围/筛选
	// 收窄，再 OFFSET/LIMIT 截断，同一顺序不能反过来（IDE-29）。
	Offset int
	// ServerIDs 只保留「目标服务器（release_runs）与本集合有交集」的发布；nil 表示不限。
	//
	// 关键：范围过滤必须与 LIMIT 在同一条 SQL 里、且排在 LIMIT 之前。先在 Go 里取
	// 全局最新 N 条再按范围筛，会把范围用户自己那条早于窗口的发布截掉，前端于是
	// 显示「你所授权分组与服务器范围内暂无发布记录」——发布明明存在，用户只能去
	// 怀疑权限配置（F2 的事实性误报）。nil = 不限；非 nil 空切片 = 范围为空，
	// ListReleases 直接返回空列表（不再依赖调用方先判空）。
	ServerIDs []string
	// ServerID 只保留「这一台服务器参与过（在 release_runs 里有一条记录）」的发布；
	// 空串表示不限（供服务器详情「发布」tab 使用）。
	//
	// 与 ServerIDs 是**两种语义**，不能互相替代：ServerIDs 是「范围内任意一台」（any-of，
	// 调用者的可见性交集），ServerID 是「必须就是这一台」（exact）。若把单服务器查询
	// 塞进 ServerIDs，一台范围外服务器的发布只要同时打到了范围内另一台，就会因为
	// any-of 命中而被返回——等于告诉调用者「这台你看不到的机器参与过这次发布」。
	// 范围收窄仍由调用方填 ServerIDs，两者取交集（同一台机器两个条件都命中才返回）。
	ServerID string
}

// ListReleases 返回发布列表（按创建时间倒序）。
func (s *Store) ListReleases(ctx context.Context, f ReleaseFilter) ([]Release, error) {
	if f.Limit <= 0 {
		f.Limit = 100
	}
	if f.ServerIDs != nil && len(f.ServerIDs) == 0 {
		// 非 nil 空切片 = 范围为空：没有任何服务器可见，直接返回空列表（语义与结构体
		// 注释一致；历史上「len>0 才拼条件」让空切片变成不限，属于潜伏越权）。
		return []Release{}, nil
	}
	query := `SELECT ` + releaseColumns + releaseFrom + ` WHERE 1 = 1`
	args := make([]any, 0, 4+len(f.ServerIDs))
	if f.AppID != "" {
		query += ` AND releases.app_id = ?`
		args = append(args, f.AppID)
	}
	if f.Status != "" {
		query += ` AND releases.status = ?`
		args = append(args, f.Status)
	}
	if f.ServerID != "" {
		// 单服务器过滤：用 EXISTS 而不是 JOIN，行的粒度不变（一条发布多条 run，JOIN 会
		// 把同一发布复制成多行，ORDER BY 与 LIMIT 随之失真）。和下面的范围 EXISTS 一样
		// 写在 WHERE 里，所以「先筛选、后 OFFSET/LIMIT」的顺序由 SQL 保证。
		query += ` AND EXISTS (SELECT 1 FROM release_runs rr_srv WHERE rr_srv.release_id = releases.id AND rr_srv.server_id = ?)`
		args = append(args, f.ServerID)
	}
	if len(f.ServerIDs) > 0 {
		// EXISTS 子查询写在 WHERE 里，因此与 LIMIT 一起由 SQLite 执行：先筛范围、再截断，
		// 范围用户不会因为「范围内发布不在全局最新 N 条」而看到空列表（F2）。
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(f.ServerIDs)), ",")
		query += ` AND EXISTS (SELECT 1 FROM release_runs rr WHERE rr.release_id = releases.id AND rr.server_id IN (` + placeholders + `))`
		for _, id := range f.ServerIDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY releases.created_at DESC, releases.id DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询发布列表: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Release, 0, f.Limit)
	for rows.Next() {
		rel, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布列表: %w", err)
	}
	return out, nil
}

// UpdateReleaseStatus 更新发布状态与起止时间（nil 表示不改）。
func (s *Store) UpdateReleaseStatus(ctx context.Context, id, status string, startedAt, finishedAt *int64) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE releases SET status = ?,
		        started_at = COALESCE(?, started_at),
		        finished_at = ?
		  WHERE id = ?`,
		status, nullableInt(startedAt), nullableInt(finishedAt), id); err != nil {
		return fmt.Errorf("更新发布 %s 状态: %w", id, err)
	}
	return nil
}

// SummarizeReleaseStatus 依据各 run 的状态计算发布整体状态（契约第 23 节）。
func (s *Store) SummarizeReleaseStatus(ctx context.Context, releaseID string) (string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM release_runs WHERE release_id = ? GROUP BY status`, releaseID)
	if err != nil {
		return "", fmt.Errorf("统计发布 %s 的 run 状态: %w", releaseID, err)
	}
	defer func() { _ = rows.Close() }()

	counts := map[string]int{}
	total := 0
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return "", fmt.Errorf("扫描 run 状态: %w", err)
		}
		counts[status] = n
		total += n
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("遍历 run 状态: %w", err)
	}
	if total == 0 {
		return ReleaseStatusPending, nil
	}

	switch {
	case counts[ReleaseStatusRunning] > 0:
		return ReleaseStatusRunning, nil
	case counts[ReleaseStatusPending] > 0:
		return ReleaseStatusPending, nil
	case counts[ReleaseStatusFailed] > 0:
		return ReleaseStatusFailed, nil
	// 只要没有失败，存在取消即视为取消：用户主动中止的发布（已成功的机器保持 success、
	// 未开始的标记 canceled）不应被汇总成 failed，否则页面上「自己点的中止」会显示「失败」。
	case counts[ReleaseStatusCanceled] > 0:
		return ReleaseStatusCanceled, nil
	case counts[ReleaseStatusSuccess] == total:
		return ReleaseStatusSuccess, nil
	default:
		return ReleaseStatusFailed, nil
	}
}

// ReleaseRunsSummary 是一次发布的目标服务器执行结果聚合（列表用四态计数）。
//
// 五段之和恒等于 Total：pending/running 归入 Active，success/failed/canceled 各自
// 独立成段。「已取消」必须单独计数——既不能并进 Active（它不是「还在跑」），也不能
// 并进 Failed（用户自己点的中止不是失败）。否则「成功 + 失败 + 进行中」加总对不上
// 发布的目标台数，列表上的进度就是错的。
type ReleaseRunsSummary struct {
	Success  int `json:"success"`
	Failed   int `json:"failed"`
	Active   int `json:"active"`
	Canceled int `json:"canceled"`
	Total    int `json:"total"`
}

// ReleaseTargetPreview 是目标服务器摘要中的一条（仅用于列表）。
//
// ServerName 在服务器已被删除时为**空串**（不省略字段），由前端用 ServerID 兜底，
// 与发布详情里 runs 的既有语义一致。全量目标服务器仍在发布详情的 runs 里。
type ReleaseTargetPreview struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Status     string `json:"status"`
}

// ReleaseRunsAggregate 是单次发布在列表里的聚合结果。
type ReleaseRunsAggregate struct {
	Summary ReleaseRunsSummary
	// TargetCount 是目标服务器总数，可能大于 len(Targets)：列表只回前几台。
	TargetCount int
	// Targets 按 server_id 升序稳定排列，长度 ≤ 调用方给的 previewLimit。
	Targets []ReleaseTargetPreview
}

// SummarizeReleaseRuns 批量聚合一批发布的执行结果（四态计数 + 目标服务器摘要）。
//
// 固定两条语句，与发布条数无关（列表禁止逐条查 release_runs 的 N+1）：
//  1. 按 (release_id, status) 分组计数 → runs_summary；
//  2. 按 (release_id, server_id) 取 run 明细 LEFT JOIN servers 取名 → targets。
//
// targets 按 server_id 升序（稳定顺序：同一发布「前 3 台」不会每次换人），只回
// previewLimit 条，总数走 TargetCount；previewLimit ≤ 0 时只计数不回名称。
// 返回的 map 对每个传入 ID 都有条目（无 run 时为零值），调用方无需判存在。
func (s *Store) SummarizeReleaseRuns(ctx context.Context, releaseIDs []string, previewLimit int) (map[string]ReleaseRunsAggregate, error) {
	out := make(map[string]ReleaseRunsAggregate, len(releaseIDs))
	ids := make([]string, 0, len(releaseIDs))
	for _, id := range releaseIDs {
		if id == "" {
			continue
		}
		if _, ok := out[id]; ok {
			continue
		}
		out[id] = ReleaseRunsAggregate{Targets: []ReleaseTargetPreview{}}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}

	// ① 四态计数：一次分组聚合，不按发布循环查询。
	rows, err := s.db.QueryContext(ctx,
		`SELECT release_id, status, COUNT(*) FROM release_runs
		  WHERE release_id IN (`+placeholders+`)
		  GROUP BY release_id, status`, args...)
	if err != nil {
		return nil, fmt.Errorf("统计发布执行结果: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var releaseID, status string
		var n int
		if err := rows.Scan(&releaseID, &status, &n); err != nil {
			return nil, fmt.Errorf("扫描发布执行结果: %w", err)
		}
		agg, ok := out[releaseID]
		if !ok {
			continue
		}
		switch status {
		case ReleaseStatusSuccess:
			agg.Summary.Success += n
		case ReleaseStatusFailed:
			agg.Summary.Failed += n
		case ReleaseStatusCanceled:
			agg.Summary.Canceled += n
		default:
			// pending / running 以及任何未终结态都算「进行中」：刚创建的发布
			// 必须显示 0/0/N/0/N，而不是全 0（那会被前端当成「没有目标」）。
			agg.Summary.Active += n
		}
		agg.Summary.Total += n
		out[releaseID] = agg
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布执行结果: %w", err)
	}

	if previewLimit <= 0 {
		previewLimit = 0
	}

	// ② 目标服务器摘要：同一条语句取全量明细，按 server_id 排序后只留前 previewLimit 条，
	// 其余只计数——避免长发布把列表响应撑大，也避免逐条查询。
	rows2, err := s.db.QueryContext(ctx,
		`SELECT rr.release_id, rr.server_id, rr.status, COALESCE(s.name, '')
		   FROM release_runs rr LEFT JOIN servers s ON s.id = rr.server_id
		  WHERE rr.release_id IN (`+placeholders+`)
		  ORDER BY rr.release_id ASC, rr.server_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询发布目标服务器摘要: %w", err)
	}
	defer func() { _ = rows2.Close() }()
	for rows2.Next() {
		var releaseID string
		var target ReleaseTargetPreview
		if err := rows2.Scan(&releaseID, &target.ServerID, &target.Status, &target.ServerName); err != nil {
			return nil, fmt.Errorf("扫描发布目标服务器摘要: %w", err)
		}
		agg, ok := out[releaseID]
		if !ok {
			continue
		}
		agg.TargetCount++
		if len(agg.Targets) < previewLimit {
			agg.Targets = append(agg.Targets, target)
		}
		out[releaseID] = agg
	}
	if err := rows2.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布目标服务器摘要: %w", err)
	}
	return out, nil
}

// scanRelease 把一行映射为 Release。
func scanRelease(row interface{ Scan(...any) error }) (*Release, error) {
	var (
		rel                   Release
		artifactID, createdBy sql.NullString
		startedAt, finishedAt sql.NullInt64
		concurrency           int
		strategy              sql.NullString
		canaryCount           sql.NullInt64
		holdSeconds           sql.NullInt64
		appName, appSlug      sql.NullString
	)
	err := row.Scan(&rel.ID, &rel.AppID, &rel.TemplateID, &rel.Version, &artifactID,
		&rel.TemplateSnapshot, &rel.Status, &createdBy, &rel.CreatedAt, &startedAt, &finishedAt, &concurrency,
		&strategy, &canaryCount, &holdSeconds, &appName, &appSlug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("查询发布: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("扫描发布: %w", err)
	}
	rel.ArtifactID = strPtr(artifactID)
	rel.CreatedBy = strPtr(createdBy)
	rel.StartedAt = intPtr(startedAt)
	rel.FinishedAt = intPtr(finishedAt)
	rel.Concurrency = concurrency
	// LEFT JOIN 未命中（应用已删）时为 NULL，归一为空串而不是报错。
	rel.AppName = appName.String
	rel.AppSlug = appSlug.String
	rel.Strategy = strings.TrimSpace(strategy.String)
	if rel.Strategy == "" {
		rel.Strategy = ReleaseStrategyAll
	}
	if canaryCount.Valid {
		rel.CanaryCount = int(canaryCount.Int64)
	}
	if holdSeconds.Valid {
		rel.HoldSeconds = int(holdSeconds.Int64)
	}
	return &rel, nil
}

// ------------------------------------------------ 发布任务 ------------------------------------------------

// releaseRunColumns 是 release_runs 表的固定列顺序。
const releaseRunColumns = `id, release_id, server_id, status, exit_code, message, failed_step,
	prev_release_id, started_at, finished_at`

// GetReleaseRun 按 (发布, 服务器) 查询执行单元。
func (s *Store) GetReleaseRun(ctx context.Context, releaseID, serverID string) (*ReleaseRun, error) {
	return scanReleaseRun(s.db.QueryRowContext(ctx,
		`SELECT `+releaseRunColumns+` FROM release_runs WHERE release_id = ? AND server_id = ?`,
		releaseID, serverID))
}

// ListReleaseRuns 返回一次发布的全部执行单元（稳定按 server_id 排序）。
func (s *Store) ListReleaseRuns(ctx context.Context, releaseID string) ([]ReleaseRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+releaseRunColumns+` FROM release_runs WHERE release_id = ? ORDER BY server_id ASC`, releaseID)
	if err != nil {
		return nil, fmt.Errorf("查询发布任务: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ReleaseRun, 0, 4)
	for rows.Next() {
		run, err := scanReleaseRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布任务: %w", err)
	}
	return out, nil
}

// ListReleaseRunsByStatus 返回指定状态的执行单元（并发调度与重试用）。
func (s *Store) ListReleaseRunsByStatus(ctx context.Context, releaseID, status string) ([]ReleaseRun, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+releaseRunColumns+` FROM release_runs WHERE release_id = ? AND status = ? ORDER BY server_id ASC`,
		releaseID, status)
	if err != nil {
		return nil, fmt.Errorf("按状态查询发布任务: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ReleaseRun, 0, 4)
	for rows.Next() {
		run, err := scanReleaseRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布任务: %w", err)
	}
	return out, nil
}

// UpdateReleaseRun 更新执行单元的状态、退出码、消息、失败步骤与起止时间。
func (s *Store) UpdateReleaseRun(ctx context.Context, run ReleaseRun) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE release_runs SET status = ?, exit_code = ?, message = ?, failed_step = ?,
		        prev_release_id = COALESCE(?, prev_release_id), started_at = COALESCE(?, started_at),
		        finished_at = ?
		  WHERE id = ?`,
		run.Status, nullableInt(statusCodeToPtr(run.ExitCode)), nullableStr(run.Message), nullableStr(run.FailedStep),
		nullableStr(run.PrevReleaseID), nullableInt(run.StartedAt), nullableInt(run.FinishedAt), run.ID)
	if err != nil {
		return fmt.Errorf("更新发布任务 %s: %w", run.ID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新发布任务 %s 后读取影响行数: %w", run.ID, err)
	}
	if affected == 0 {
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM release_runs WHERE id = ?`, run.ID).Scan(&exists); err != nil {
			return fmt.Errorf("确认发布任务 %s 是否存在: %w", run.ID, err)
		}
		if exists == 0 {
			return fmt.Errorf("更新发布任务 %s: %w", run.ID, ErrNotFound)
		}
	}
	return nil
}

// ResetReleaseRunsForRetry 把指定的执行单元重置为 pending 并清空上次结果与日志。
//
// 清空日志是为了让重试的 seq 空间从 1 开始，避免与上次尝试混在一起（前端按 seq 增量读）。
func (s *Store) ResetReleaseRunsForRetry(ctx context.Context, releaseID string, serverIDs []string) (int, error) {
	if len(serverIDs) == 0 {
		return 0, nil
	}
	reset := 0
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, serverID := range serverIDs {
			var runID string
			err := tx.QueryRowContext(ctx,
				`SELECT id FROM release_runs WHERE release_id = ? AND server_id = ? AND status = ?`,
				releaseID, serverID, ReleaseStatusFailed).Scan(&runID)
			if errors.Is(err, sql.ErrNoRows) {
				continue // 非 failed 的服务器不重跑
			}
			if err != nil {
				return fmt.Errorf("查询待重试任务 %s/%s: %w", releaseID, serverID, err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE release_runs SET status = ?, exit_code = NULL, message = NULL, failed_step = NULL,
				        started_at = NULL, finished_at = NULL WHERE id = ?`,
				ReleaseStatusPending, runID); err != nil {
				return fmt.Errorf("重置发布任务 %s: %w", runID, err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM release_logs WHERE release_run_id = ?`, runID); err != nil {
				return fmt.Errorf("清理重试任务的旧日志 %s: %w", runID, err)
			}
			reset++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return reset, nil
}

// CancelPendingRuns 把仍处于 pending/running 的执行单元置为 canceled，返回受影响数量。
func (s *Store) CancelPendingRuns(ctx context.Context, releaseID string, serverIDs []string, ts int64) (int, error) {
	canceled := 0
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		query := `UPDATE release_runs SET status = ?, message = ?, finished_at = ?
		           WHERE release_id = ? AND status IN (?, ?)`
		args := []any{ReleaseStatusCanceled, "已被用户取消", ts, releaseID, ReleaseStatusPending, ReleaseStatusRunning}
		if len(serverIDs) > 0 {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(serverIDs)), ",")
			query += ` AND server_id IN (` + placeholders + `)`
			for _, id := range serverIDs {
				args = append(args, id)
			}
		}
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("取消发布任务: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("取消发布任务后读取影响行数: %w", err)
		}
		canceled = int(n)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return canceled, nil
}

// scanReleaseRun 把一行映射为 ReleaseRun。
func scanReleaseRun(row interface{ Scan(...any) error }) (*ReleaseRun, error) {
	var (
		run                       ReleaseRun
		exitCode                  sql.NullInt64
		message, failedStep, prev sql.NullString
		startedAt, finishedAt     sql.NullInt64
	)
	err := row.Scan(&run.ID, &run.ReleaseID, &run.ServerID, &run.Status, &exitCode,
		&message, &failedStep, &prev, &startedAt, &finishedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("查询发布任务: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("扫描发布任务: %w", err)
	}
	run.ExitCode = int64PtrToIntPtr(exitCode)
	run.Message = strPtr(message)
	run.FailedStep = strPtr(failedStep)
	run.PrevReleaseID = strPtr(prev)
	run.StartedAt = intPtr(startedAt)
	run.FinishedAt = intPtr(finishedAt)
	return &run, nil
}

// ------------------------------------------------ 发布日志 ------------------------------------------------

// AppendReleaseLog 追加一条发布日志，返回分配的 seq。
//
// seq 在事务内按 `MAX(seq)+1` 分配，保证同一 run 内**严格单调递增且并发安全**
// （SQLite 单写连接 + 事务），与 agent 侧 seq 无关，避免两条通道混用时序号冲突。
func (s *Store) AppendReleaseLog(ctx context.Context, runID, stream, chunk string, ts int64) (int64, error) {
	if runID == "" {
		return 0, errors.New("追加发布日志: release_run_id 为空")
	}
	if stream != "stdout" && stream != "stderr" && stream != "system" {
		stream = "stdout"
	}
	if chunk == "" {
		return 0, nil // 空分块不入库，避免噪声
	}
	var seq int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) + 1 FROM release_logs WHERE release_run_id = ?`, runID).Scan(&seq); err != nil {
			return fmt.Errorf("分配日志序号 %s: %w", runID, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO release_logs (release_run_id, seq, ts, stream, chunk) VALUES (?, ?, ?, ?, ?)`,
			runID, seq, ts, stream, chunk); err != nil {
			return fmt.Errorf("写入发布日志 %s#%d: %w", runID, seq, err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return seq, nil
}

// ListReleaseLogs 按 seq 增量返回日志（after_seq 之前的已读部分不再返回）。
func (s *Store) ListReleaseLogs(ctx context.Context, runID string, afterSeq int64, limit int) ([]ReleaseLog, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT release_run_id, seq, ts, stream, chunk FROM release_logs
		  WHERE release_run_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?`,
		runID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("查询发布日志: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ReleaseLog, 0, 64)
	for rows.Next() {
		var item ReleaseLog
		if err := rows.Scan(&item.ReleaseRunID, &item.Seq, &item.TS, &item.Stream, &item.Chunk); err != nil {
			return nil, fmt.Errorf("扫描发布日志: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布日志: %w", err)
	}
	return out, nil
}

// CountReleaseLogs 统计某次执行的日志条数。
func (s *Store) CountReleaseLogs(ctx context.Context, runID string) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM release_logs WHERE release_run_id = ?`, runID).Scan(&n); err != nil {
		return 0, fmt.Errorf("统计发布日志: %w", err)
	}
	return n, nil
}

// DeleteReleaseLogsBefore 清理 before（Unix 毫秒）之前的发布日志，返回删除条数。
func (s *Store) DeleteReleaseLogsBefore(ctx context.Context, before int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM release_logs WHERE ts < ?`, before)
	if err != nil {
		return 0, fmt.Errorf("清理历史发布日志: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("清理历史发布日志后读取影响行数: %w", err)
	}
	return n, nil
}

// ReleaseServerIDs 返回发布 -> 目标服务器 ID 集合（来自 release_runs）。
//
// 资源级授权用它判定「该发布是否与调用者范围有交集」。
func (s *Store) ReleaseServerIDs(ctx context.Context, releaseIDs []string) (map[string][]string, error) {
	out := make(map[string][]string, len(releaseIDs))
	if len(releaseIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(releaseIDs)), ",")
	args := make([]any, 0, len(releaseIDs))
	for _, id := range releaseIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT release_id, server_id FROM release_runs WHERE release_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询发布目标服务器: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var releaseID, serverID string
		if err := rows.Scan(&releaseID, &serverID); err != nil {
			return nil, fmt.Errorf("扫描发布目标服务器: %w", err)
		}
		out[releaseID] = append(out[releaseID], serverID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历发布目标服务器: %w", err)
	}
	return out, nil
}
