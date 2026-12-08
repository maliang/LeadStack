package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/maliang/leadstack/internal/credential"
	"github.com/maliang/leadstack/internal/deploy"
	"github.com/maliang/leadstack/internal/panel/baota"
	"github.com/maliang/leadstack/internal/store"
)

// PanelClient 是宝塔面板操作的最小集合（便于用替身做单测）。
type PanelClient interface {
	Ping(ctx context.Context) error
	EnsureSite(ctx context.Context, req baota.AddSiteRequest) (*baota.Site, bool, error)
	UploadFile(ctx context.Context, dir, filename string, content []byte) error
	Unzip(ctx context.Context, zipPath, destDir string) error
	ZipDir(ctx context.Context, dir, zipPath string) error
}

// PanelClientFactory 按配置构造面板客户端（测试可注入替身）。
type PanelClientFactory func(cfg baota.Config) (PanelClient, error)

// 宝塔面板部署的常量。
const (
	// baotaWWWRoot 是宝塔面板的默认站点根目录。
	baotaWWWRoot = "/www/wwwroot"
	// baotaMaxArtifactBytes 是经面板 API 上传的制品上限（SaveFileBody 走 base64，过大会拖垮面板）。
	baotaMaxArtifactBytes = 16 << 20
	// baotaHealthTimeout 是健康检查总超时。
	baotaHealthTimeout = 30 * time.Second
)

// defaultPanelFactory 用真实宝塔客户端。
func defaultPanelFactory(cfg baota.Config) (PanelClient, error) {
	c, err := baota.New(cfg)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// runOneBaota 通过宝塔面板 API 完成一次部署。
//
// 与 builtin（SSH/agent 执行 shell 计划）并列的第二条执行通道，流程：
//
//	连接校验 → 确保站点存在（已有站点绝不改写）→ 读取并校验制品 →
//	备份站点目录（best-effort）→ 上传 zip → 解压覆盖 →（可选）健康检查 → 汇总状态
//
// 任一步失败都会尽量把站点目录恢复成备份版本，并把失败步骤写进 release_run。
func (o *deployOrchestrator) runOneBaota(ctx context.Context, release *store.Release, app *store.App,
	artifact *store.Artifact, run store.ReleaseRun, logf func(stream, chunk string)) {

	logf("system", "=== 宝塔面板部署通道 ===\n")
	if o.cipher == nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "宝塔面板部署需要启用凭证加密（cipher 未初始化）", nil, logf)
		return
	}
	srv, err := o.st.GetServer(ctx, run.ServerID)
	if err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "读取服务器失败: "+err.Error(), nil, logf)
		return
	}
	if srv.PanelCredentialID == nil || strings.TrimSpace(*srv.PanelCredentialID) == "" {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1,
			"该服务器未绑定宝塔面板凭据（应用部署方式为 baota）", nil, logf)
		return
	}
	client, err := o.panelClientFor(ctx, *srv.PanelCredentialID)
	if err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, err.Error(), nil, logf)
		return
	}

	siteName := strings.TrimSpace(derefStr(app.SiteName))
	if siteName == "" {
		siteName = app.Slug
	}
	sitePath := path.Join(baotaWWWRoot, siteName)
	port := 80
	if app.SitePort != nil && *app.SitePort > 0 {
		port = *app.SitePort
	}
	siteKind := strings.ToLower(strings.TrimSpace(derefStr(app.SiteType)))
	if siteKind == "" {
		siteKind = "static"
	}
	logf("system", fmt.Sprintf("面板站点：%s（%s，端口 %d，类型 %s）\n", siteName, sitePath, port, siteKind))

	// 1) 连接校验（地址/密钥/白名单）。
	logf("system", "--- [1/6] 校验面板连接 ---\n")
	if err := client.Ping(ctx); err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "面板连接失败: "+err.Error(), strPtrOrNil("panel.ping"), logf)
		return
	}

	// 2) 确保站点存在；已存在的站点只复用，不改写其目录/端口。
	logf("system", "--- [2/6] 确保站点存在 ---\n")
	site, created, err := client.EnsureSite(ctx, baota.AddSiteRequest{
		Name: siteName, Path: sitePath, Port: port, Kind: siteKind, Note: "LeadStack 自动部署",
	})
	if err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "创建/查询站点失败: "+err.Error(), strPtrOrNil("panel.site"), logf)
		return
	}
	if created {
		logf("system", "已新建站点 "+site.Name+"\n")
	} else {
		logf("system", "复用已有站点 "+site.Name+"（未改动其配置）\n")
		if p := strings.TrimSpace(site.Path); p != "" && p != sitePath {
			sitePath = p // 以面板上已有的目录为准
			logf("system", "以面板记录为准，部署目录改为 "+sitePath+"\n")
		}
	}

	// 3) 读取制品并校验（宝塔通道要求 zip）。
	logf("system", "--- [3/6] 读取并校验制品 ---\n")
	data, err := o.loadArtifactForPanel(ctx, artifact)
	if err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, err.Error(), strPtrOrNil("artifact"), logf)
		return
	}
	if len(data) > baotaMaxArtifactBytes {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, fmt.Sprintf(
			"制品 %d 字节超过宝塔 API 上传上限 %d 字节；请改用 builtin（SSH/agent）通道或拆分制品",
			len(data), baotaMaxArtifactBytes), strPtrOrNil("artifact"), logf)
		return
	}
	logf("system", fmt.Sprintf("制品 %d 字节，sha256 校验通过（如已配置）\n", len(data)))

	// 4) 备份当前站点目录（best-effort，失败只告警）。
	backupPath := fmt.Sprintf("%s.backup-%d.zip", sitePath, time.Now().Unix())
	logf("system", "--- [4/6] 备份当前站点目录 ---\n")
	backupOK := true
	if err := client.ZipDir(ctx, sitePath, backupPath); err != nil {
		backupOK = false
		logf("system", "备份失败（将无法自动回滚）: "+err.Error()+"\n")
	} else {
		logf("system", "已备份到 "+backupPath+"\n")
	}

	// 5) 上传 zip 并解压覆盖。
	logf("system", "--- [5/6] 上传并解压制品 ---\n")
	remoteZip := fmt.Sprintf("%s-release-%s.zip", siteName, release.ID)
	if err := client.UploadFile(ctx, baotaWWWRoot, remoteZip, data); err != nil {
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "上传制品失败: "+err.Error(), strPtrOrNil("upload"), logf)
		return
	}
	remoteZipPath := path.Join(baotaWWWRoot, remoteZip)
	if err := client.Unzip(ctx, remoteZipPath, sitePath); err != nil {
		logf("system", "解压失败，尝试回滚到备份版本\n")
		if backupOK {
			if rbErr := client.Unzip(ctx, backupPath, sitePath); rbErr != nil {
				logf("system", "回滚失败: "+rbErr.Error()+"\n")
			} else {
				logf("system", "已回滚到备份版本\n")
			}
		}
		o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "解压站点失败: "+err.Error(), strPtrOrNil("unzip"), logf)
		return
	}

	// 6) 健康检查（可选）：端口上取站点根/指定路径。
	if hp := strings.TrimSpace(derefStr(app.HealthcheckPath)); hp == "" {
		// 与 builtin 通道一致：跳过必须留痕（A4）。
		logf("system", "跳过健康检查：未配置 healthcheck_path\n")
	} else {
		healthURL := fmt.Sprintf("http://%s:%d%s", srv.Host, port, normalizeHealthPath(hp))
		logf("system", "--- [6/6] 健康检查 "+healthURL+" ---\n")
		if err := waitHTTPHealthy(ctx, healthURL); err != nil {
			reason := healthCheckReason(err)
			logf("system", "健康检查失败: "+reason+"\n")
			if backupOK {
				if rbErr := client.Unzip(ctx, backupPath, sitePath); rbErr != nil {
					logf("system", "回滚失败: "+rbErr.Error()+"\n")
				} else {
					logf("system", "已回滚到备份版本\n")
				}
			}
			var hce *healthCheckError
			if errors.As(err, &hce) && hce.isConnectionFailure() {
				reason += healthCheckHint
			}
			// failed_step 统一用 deploy.StepHealthCheck（不用字面量 "healthcheck"）。
			o.finishRun(ctx, run, store.ReleaseStatusFailed, -1, "部署后健康检查失败: "+reason, strPtrOrNil(deploy.StepHealthCheck), logf)
			return
		}
		logf("system", "健康检查通过\n")
	}

	msg := fmt.Sprintf("宝塔面板部署成功：站点 %s（%s）", siteName, sitePath)
	o.finishRun(ctx, run, store.ReleaseStatusSuccess, 0, msg, nil, logf)
}

// panelClientFor 读取服务器绑定的面板凭据并构造客户端。
func (o *deployOrchestrator) panelClientFor(ctx context.Context, credentialID string) (PanelClient, error) {
	cred, err := o.st.GetCredential(ctx, credentialID)
	if err != nil {
		return nil, fmt.Errorf("读取面板凭据失败: %w", err)
	}
	if cred.Kind != string(credential.KindBaota) {
		return nil, fmt.Errorf("凭据 %s 不是宝塔面板类型（实际 %s）", cred.Name, cred.Kind)
	}
	plain, err := o.cipher.Decrypt(cred.SecretEnc)
	if err != nil {
		return nil, fmt.Errorf("解密面板凭据失败: %w", err)
	}
	secret, err := credential.Unmarshal(plain)
	if err != nil {
		return nil, fmt.Errorf("解析面板凭据失败: %w", err)
	}
	if strings.TrimSpace(secret.PanelURL) == "" || strings.TrimSpace(secret.APIKey) == "" {
		return nil, errors.New("面板凭据缺少 panel_url 或 api_key")
	}
	factory := o.panelFactory
	if factory == nil {
		factory = defaultPanelFactory
	}
	return factory(baota.Config{
		BaseURL:            secret.PanelURL,
		APIKey:             secret.APIKey,
		InsecureSkipVerify: secret.InsecureSkipVerify,
	})
}

// loadArtifactForPanel 读取制品内容（upload 走控制端存储，url 走下载），并做 sha256/zip 校验。
func (o *deployOrchestrator) loadArtifactForPanel(ctx context.Context, artifact *store.Artifact) ([]byte, error) {
	if artifact == nil {
		return nil, errors.New("宝塔面板部署需要制品（zip）")
	}
	var data []byte
	switch artifact.Kind {
	case store.ArtifactKindUpload:
		if o.artifactsDir == "" {
			return nil, errors.New("制品存储目录未配置，无法读取上传制品")
		}
		raw, err := os.ReadFile(filepath.Join(o.artifactsDir, artifactFileName(artifact.ID)))
		if err != nil {
			return nil, fmt.Errorf("读取制品文件失败: %w", err)
		}
		data = raw
	case store.ArtifactKindURL:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, artifact.Location, nil)
		if err != nil {
			return nil, fmt.Errorf("构造制品下载请求失败: %w", err)
		}
		client := &http.Client{Timeout: 60 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("下载制品失败: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("下载制品失败：HTTP %d", resp.StatusCode)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, baotaMaxArtifactBytes+1))
		if err != nil {
			return nil, fmt.Errorf("读取制品响应失败: %w", err)
		}
		data = raw
	default:
		return nil, fmt.Errorf("宝塔面板部署不支持制品类型 %q（请使用 zip 上传制品）", artifact.Kind)
	}
	if artifact.SHA256 != nil && strings.TrimSpace(*artifact.SHA256) != "" {
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, strings.TrimSpace(*artifact.SHA256)) {
			return nil, fmt.Errorf("制品 sha256 校验失败：期望 %s，实际 %s", *artifact.SHA256, got)
		}
	}
	if len(data) < 4 || !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return nil, errors.New("宝塔面板部署要求 zip 制品（解压由面板完成），当前制品不是 zip")
	}
	return data, nil
}

// normalizeHealthPath 保证路径以 / 开头。
func normalizeHealthPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

// maxHealthcheckPathLen 是 healthcheck_path 的长度上限（SPEC §5 B-09）。
const maxHealthcheckPathLen = 200

// validateHealthcheckPath 校验并规整健康检查路径（B-09 / A9a）。
//
// 空串表示不配置健康检查；非空时必须以 / 开头、不含空白字符、不含查询串/锚点、
// 长度 ≤ maxHealthcheckPathLen。返回 trim 后的值。
func validateHealthcheckPath(raw string) (string, error) {
	hp := strings.TrimSpace(raw)
	if hp == "" {
		return "", nil
	}
	if len(hp) > maxHealthcheckPathLen {
		return "", fmt.Errorf("healthcheck_path 过长（≤%d 字符）", maxHealthcheckPathLen)
	}
	if !strings.HasPrefix(hp, "/") {
		return "", errors.New("healthcheck_path 必须以 / 开头")
	}
	if strings.ContainsAny(hp, " \t\r\n") {
		return "", errors.New("healthcheck_path 不能包含空白字符")
	}
	if strings.ContainsAny(hp, "?#") {
		return "", errors.New("healthcheck_path 不能包含 ? 或 #（只接受路径部分）")
	}
	return hp, nil
}

// healthCheckError 区分健康检查失败的两种原因，供失败文案与 hint 使用（R4）。
type healthCheckError struct {
	// StatusCode 非 0 表示拿到了 HTTP 响应（非 2xx）。
	StatusCode int
	// Err 是连接失败/超时的底层错误。
	Err error
}

func (e *healthCheckError) Error() string {
	if e.StatusCode != 0 {
		return fmt.Sprintf("健康检查返回 HTTP %d（期望 2xx）", e.StatusCode)
	}
	if e.Err != nil {
		return "健康检查连接失败: " + e.Err.Error()
	}
	return "健康检查失败"
}

// isConnectionFailure 判断是否属于「连不上」类失败（用于附带 hint）。
func (e *healthCheckError) isConnectionFailure() bool { return e.StatusCode == 0 }

// healthCheckHint 是连接失败时附带的排查提示（R4）。
const healthCheckHint = "（若目标机是 agent 接入的内网地址，控制端可能直连不通：把 healthcheck_port 指向可达端口，或留空 healthcheck_path 跳过探测）"

// healthCheckReason 把健康检查错误规整成 R4 文案（HTTP 码 / 连接失败）。
func healthCheckReason(err error) string {
	var hce *healthCheckError
	if errors.As(err, &hce) {
		return hce.Error()
	}
	return "健康检查连接失败: " + err.Error()
}

// waitHTTPHealthy 轮询目标地址直到拿到 2xx 或超时。
//
// 判定口径（R4）：**仅 2xx 视为健康**；3xx/4xx 立即判不健康（重定向/鉴权页不是健康），
// 5xx、连接失败、超时按 1s 间隔重试至总预算（baotaHealthTimeout）。
func waitHTTPHealthy(ctx context.Context, url string) error {
	deadline := time.Now().Add(baotaHealthTimeout)
	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err == nil {
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
				statusErr := &healthCheckError{StatusCode: resp.StatusCode}
				// 3xx/4xx 是确定性结果（重定向到登录页、路径写错），重试没有意义。
				if resp.StatusCode < 500 {
					return statusErr
				}
				lastErr = statusErr
			} else {
				lastErr = &healthCheckError{Err: err}
			}
		} else {
			lastErr = &healthCheckError{Err: err}
		}
		if time.Now().After(deadline) {
			if lastErr == nil {
				lastErr = &healthCheckError{Err: errors.New("超时")}
			}
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// derefStr 安全解引用字符串指针。
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// appSiteConfig 是应用部署方式与面板站点配置的规整结果。
type appSiteConfig struct {
	Provider        string
	SiteName        *string
	SitePort        *int
	SiteType        *string
	HealthcheckPath *string
}

// siteNamePattern 约束面板站点名（同时作为默认域名占位）。
var siteNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// normalizeAppSite 校验并规整「创建应用」时的 provider 与站点配置。
func (a *API) normalizeAppSite(provider, siteName string, sitePort *int, siteType, healthcheckPath string) (appSiteConfig, error) {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		p = store.AppProviderBuiltin
	}
	cfg := appSiteConfig{Provider: p}
	switch p {
	case store.AppProviderBuiltin:
		// builtin 通道不用面板站点字段，但 healthcheck_path 是两条通道共用的（部署后 HTTP 探测）。
		hp, herr := validateHealthcheckPath(healthcheckPath)
		if herr != nil {
			return cfg, herr
		}
		if hp != "" {
			cfg.HealthcheckPath = &hp
		}
		return cfg, nil
	case store.AppProviderBaota:
	default:
		return cfg, fmt.Errorf("provider 只能是 builtin 或 baota")
	}
	name := strings.TrimSpace(siteName)
	if name != "" {
		if !siteNamePattern.MatchString(name) {
			return cfg, fmt.Errorf("site_name 只能是 [A-Za-z0-9._-]（≤100 字符）")
		}
		cfg.SiteName = &name
	}
	if sitePort != nil {
		if *sitePort <= 0 || *sitePort > 65535 {
			return cfg, fmt.Errorf("site_port 必须在 1-65535 之间")
		}
		port := *sitePort
		cfg.SitePort = &port
	}
	st := strings.ToLower(strings.TrimSpace(siteType))
	if st == "" {
		st = "static"
	}
	if st != "static" && st != "php" {
		return cfg, fmt.Errorf("site_type 目前只支持 static 或 php（node 站点的进程管理不在 v1 范围）")
	}
	cfg.SiteType = &st
	hp, herr := validateHealthcheckPath(healthcheckPath)
	if herr != nil {
		return cfg, herr
	}
	if hp != "" {
		cfg.HealthcheckPath = &hp
	}
	return cfg, nil
}

// normalizeAppSitePatch 校验并规整「修改应用」时的 provider 与站点配置（nil 表示不改）。
//
// healthcheckPath 用三态类型：缺键 = 不改；显式 null 或空串 = 清空（下面会把空串继续往下传，
// 由存储层落 NULL，IDE-7 以前这里把空串丢掉了，清空永远不生效）。
func (a *API) normalizeAppSitePatch(provider *string, siteName *string, sitePort *int, siteType *string, healthcheckPath patchString) (appSiteConfig, error) {
	cfg := appSiteConfig{}
	if provider != nil {
		p := strings.ToLower(strings.TrimSpace(*provider))
		if p != store.AppProviderBuiltin && p != store.AppProviderBaota {
			return cfg, fmt.Errorf("provider 只能是 builtin 或 baota")
		}
		cfg.Provider = p
	}
	if siteName != nil {
		name := strings.TrimSpace(*siteName)
		if name != "" && !siteNamePattern.MatchString(name) {
			return cfg, fmt.Errorf("site_name 只能是 [A-Za-z0-9._-]（≤100 字符）")
		}
		cfg.SiteName = &name
	}
	if sitePort != nil {
		if *sitePort < 0 || *sitePort > 65535 {
			return cfg, fmt.Errorf("site_port 必须在 0-65535 之间（0 表示清除）")
		}
		port := *sitePort
		cfg.SitePort = &port
	}
	if siteType != nil {
		st := strings.ToLower(strings.TrimSpace(*siteType))
		if st != "" && st != "static" && st != "php" {
			return cfg, fmt.Errorf("site_type 目前只支持 static 或 php")
		}
		cfg.SiteType = &st
	}
	if healthcheckPath.Set {
		hp, herr := validateHealthcheckPath(derefStr(healthcheckPath.Value))
		if herr != nil {
			return cfg, herr
		}
		// 空串（含显式 null）必须继续向下传：存储层用 emptyToNil 落 NULL。
		cfg.HealthcheckPath = &hp
	}
	return cfg, nil
}

// healthTarget 解析应用的健康检查目标：端口优先 healthcheck_port，其次 site_port。
func healthTarget(app *store.App) (int, string) {
	hpath := strings.TrimSpace(derefStr(app.HealthcheckPath))
	if hpath == "" {
		return 0, ""
	}
	port := 0
	if app.HealthcheckPort != nil && *app.HealthcheckPort > 0 {
		port = *app.HealthcheckPort
	} else if app.SitePort != nil && *app.SitePort > 0 {
		port = *app.SitePort
	}
	if port <= 0 {
		return 0, ""
	}
	return port, normalizeHealthPath(hpath)
}

// buildPlanFor 按部署模式选择计划构造器：release（默认）或 inplace（接管既有目录）。
func (o *deployOrchestrator) buildPlanFor(ctx context.Context, templateContent, kind string,
	artifact *store.Artifact, release *store.Release, app *store.App, root, prevReleaseID string,
	logf func(stream, chunk string)) (deploy.Plan, error) {

	if app.DeployMode == store.DeployModeScript {
		workDir := strings.TrimSpace(derefStr(app.TargetDir))
		if workDir == "" {
			workDir = strings.TrimSpace(derefStr(app.Root))
		}
		if workDir == "" {
			return deploy.Plan{}, errors.New("脚本模式需要填写工作目录（target_dir 或 root）")
		}
		if strings.TrimSpace(templateContent) == "" {
			return deploy.Plan{}, errors.New("脚本模式需要模板内容作为更新脚本（选 binary 模板并填写脚本）")
		}
		vars := map[string]string{
			deploy.VarAppSlug:        app.Slug,
			deploy.VarVersion:        release.Version,
			deploy.VarReleaseID:      release.ID,
			deploy.VarRoot:           workDir,
			deploy.VarReleaseDir:     path.Join(workDir, ".leadstack", "releases", release.ID),
			deploy.VarPrevReleaseID:  prevReleaseID,
			deploy.VarArtifactSHA256: "",
		}
		script, err := deploy.Render(templateContent, vars)
		if err != nil {
			return deploy.Plan{}, fmt.Errorf("渲染脚本模板失败: %w", err)
		}
		rollback, err := deploy.Render(derefStr(app.RollbackScript), vars)
		if err != nil {
			return deploy.Plan{}, fmt.Errorf("渲染回滚脚本失败: %w", err)
		}
		logf("system", "脚本模式：工作目录 "+workDir+"（执行模板脚本，无制品）\n")
		return deploy.BuildScript(deploy.ScriptParams{
			AppSlug:       app.Slug,
			ReleaseID:     release.ID,
			Version:       release.Version,
			WorkDir:       workDir,
			Script:        script,
			Rollback:      rollback,
			PrevReleaseID: prevReleaseID,
			Now:           store.NowMS(),
		})
	}
	if app.DeployMode == store.DeployModeInplace {
		target := strings.TrimSpace(derefStr(app.TargetDir))
		if target == "" {
			target = strings.TrimSpace(derefStr(app.Root))
		}
		if target == "" {
			return deploy.Plan{}, errors.New("接管模式需要填写目标目录（target_dir）")
		}
		envJSON := strings.TrimSpace(derefStr(app.EnvJSON))
		if envJSON != "" {
			var probe map[string]string
			if err := json.Unmarshal([]byte(envJSON), &probe); err != nil {
				return deploy.Plan{}, fmt.Errorf("环境变量必须是 {\"KEY\":\"VALUE\"} 形式的 JSON: %w", err)
			}
		}
		logf("system", "接管模式：目标目录 "+target+"（备份 → 同步 → 重启）\n")
		return deploy.BuildInplace(deploy.InplaceParams{
			AppSlug:       app.Slug,
			ReleaseID:     release.ID,
			Version:       release.Version,
			TargetDir:     target,
			PrevReleaseID: prevReleaseID,
			Artifact:      o.toDeployArtifact(ctx, artifact),
			RestartCmd:    derefStr(app.RestartCmd),
			InitScript:    derefStr(app.InitScript),
			FirstDeploy:   prevReleaseID == "",
			EnvJSON:       envJSON,
			KeepPaths:     splitKeepPaths(derefStr(app.KeepPaths)),
			Now:           store.NowMS(),
		})
	}
	return o.buildPlan(ctx, templateContent, kind, artifact, release, app, root, prevReleaseID)
}

// splitKeepPaths 把逗号/换行分隔的保留路径切成切片。
func splitKeepPaths(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if v := strings.TrimSpace(f); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// rollbackAfterHealthFailure 在「部署成功但健康检查失败」时执行计划里的回滚步骤。
func (o *deployOrchestrator) rollbackAfterHealthFailure(ctx context.Context, run store.ReleaseRun, plan deploy.Plan, logf func(stream, chunk string)) {
	if len(plan.RollbackSteps) == 0 {
		logf("system", "没有可用的回滚步骤（首次部署或模板未提供）\n")
		return
	}
	// 与 deploy.Executor 的约定一致：RollbackSteps 按**逆序**执行。
	steps := make([]deploy.Step, 0, len(plan.RollbackSteps))
	for i := len(plan.RollbackSteps) - 1; i >= 0; i-- {
		st := plan.RollbackSteps[i]
		st.Name = "rollback:" + st.Name
		steps = append(steps, st)
	}
	rb := deploy.Plan{AppSlug: plan.AppSlug, ReleaseID: plan.ReleaseID, Version: plan.Version, Root: plan.Root, Steps: steps}
	hooks := deploy.Hooks{
		OnStep: func(index int, name string) {
			logf("system", fmt.Sprintf("--- 回滚 [%d/%d] %s ---\n", index+1, len(rb.Steps), name))
		},
		OnLog: logf,
	}
	if _, err := o.exec.RunPlan(withDeployRun(ctx, run.ID), run.ServerID, rb, hooks); err != nil {
		logf("system", "回滚执行失败: "+err.Error()+"\n")
	}
}

// appDeployConfig 是部署 v2 参数的规整结果。
type appDeployConfig struct {
	DeployMode      *string
	TargetDir       *string
	RestartCmd      *string
	InitScript      *string
	EnvJSON         *string
	KeepPaths       *string
	HealthcheckPort *int
	RollbackScript  *string
}

// normalizeAppDeployV2 校验部署 v2 字段（nil 表示不改）。
func normalizeAppDeployV2(deployMode, targetDir, restartCmd, initScript, envJSON, keepPaths, rollbackScript *string, healthPort *int) (appDeployConfig, error) {
	out := appDeployConfig{}
	if deployMode != nil {
		v := strings.ToLower(strings.TrimSpace(*deployMode))
		if v != store.DeployModeRelease && v != store.DeployModeInplace && v != store.DeployModeScript {
			return out, fmt.Errorf("deploy_mode 只能是 release / inplace / script")
		}
		out.DeployMode = &v
	}
	if targetDir != nil {
		v := strings.TrimSpace(*targetDir)
		if v != "" {
			if !strings.HasPrefix(v, "/") {
				return out, fmt.Errorf("target_dir 必须是绝对路径")
			}
			if strings.ContainsAny(v, " \t\r\n") {
				return out, fmt.Errorf("target_dir 不能包含空白字符")
			}
		}
		out.TargetDir = &v
	}
	if restartCmd != nil {
		v := strings.TrimSpace(*restartCmd)
		if len(v) > 2000 {
			return out, fmt.Errorf("restart_cmd 过长（≤2000 字符）")
		}
		out.RestartCmd = &v
	}
	if initScript != nil {
		v := *initScript
		if len(v) > 64<<10 {
			return out, fmt.Errorf("init_script 过长（≤64KB）")
		}
		out.InitScript = &v
	}
	if envJSON != nil {
		v := strings.TrimSpace(*envJSON)
		if v != "" {
			var m map[string]string
			if err := json.Unmarshal([]byte(v), &m); err != nil {
				return out, fmt.Errorf(`env_json 必须是 {"KEY":"VALUE"} 形式的 JSON 对象`)
			}
			if len(m) > 100 {
				return out, fmt.Errorf("env_json 最多 100 个变量")
			}
			if len(v) > 32<<10 {
				return out, fmt.Errorf("env_json 过大（≤32KB）")
			}
			for k := range m {
				if !envKeyPattern.MatchString(k) {
					return out, fmt.Errorf("env_json 的键 %q 不合法（[A-Za-z_][A-Za-z0-9_]*）", k)
				}
			}
		}
		out.EnvJSON = &v
	}
	if keepPaths != nil {
		v := strings.TrimSpace(*keepPaths)
		for _, p := range splitKeepPaths(v) {
			// keep_paths 是 rsync 的 --exclude 参数，语义上相对于目标目录：
			// 绝对路径会被 rsync 当成另一个路径源（静默失效），必须拒绝（A9b）。
			if strings.HasPrefix(p, "/") {
				return out, fmt.Errorf("keep_paths 必须是相对目标目录的路径，不能是绝对路径：%s", p)
			}
			if strings.Contains(p, "..") {
				return out, fmt.Errorf("keep_paths 不允许包含 ..：%s", p)
			}
			if strings.ContainsAny(p, " \t\r\n") {
				return out, fmt.Errorf("keep_paths 不能包含空白字符")
			}
		}
		out.KeepPaths = &v
	}
	if rollbackScript != nil {
		v := *rollbackScript
		if len(v) > 64<<10 {
			return out, fmt.Errorf("rollback_script 过长（≤64KB）")
		}
		out.RollbackScript = &v
	}
	if healthPort != nil {
		// 0 是有语义的（表示清除，兼容旧客户端；显式 null 由 handler 归一成 0），
		// 其余必须是合法的 TCP 端口（B-09）。留空即清除是界面的推荐用法。
		if *healthPort != 0 && (*healthPort < 1 || *healthPort > 65535) {
			return out, fmt.Errorf("healthcheck_port 必须在 1-65535 之间（0 表示清除）")
		}
		p := *healthPort
		out.HealthcheckPort = &p
	}
	return out, nil
}

// envKeyPattern 约束环境变量名。
var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
