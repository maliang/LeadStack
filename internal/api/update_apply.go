package api

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"database/sql"

	"github.com/google/uuid"

	_ "modernc.org/sqlite"

	"github.com/maliang/leadstack/internal/config"
	"github.com/maliang/leadstack/internal/store"
)

// upgradeJob 是一次升级任务的进度（内存态；重启后由 state.json 反映）。
type upgradeJob struct {
	JobID         string `json:"job_id"`
	Phase         string `json:"phase"`
	TargetVersion string `json:"target_version"`
	FromVersion   string `json:"from_version"`
	StartedAt     int64  `json:"started_at"`
	FinishedAt    *int64 `json:"finished_at,omitempty"`
	BackupFile    string `json:"backup_file,omitempty"`
	SchemaChanged bool   `json:"schema_changed"`
	Error         string `json:"error,omitempty"`
	Done          bool   `json:"done"`
	// PhaseStartedAt 是进入当前阶段的毫秒时间戳；停滞看门狗据此判定阶段是否卡死。
	PhaseStartedAt int64 `json:"phase_started_at,omitempty"`
	// PhaseElapsedS 与 Stalled 是状态接口的派生字段（由 getJob 在锁内按快照计算），
	// 不参与任务本身的判定，避免调用方自己拿时间戳猜。
	PhaseElapsedS int64 `json:"phase_elapsed_s"`
	Stalled       bool  `json:"stalled"`
}

// upgrader 串行化升级执行（并发 apply 返回 409）。
type upgrader struct {
	mu      sync.Mutex
	running bool
	job     *upgradeJob
	// stallTimeout 读取当前的停滞超时配置；用闭包而不是快照，测试在构造后改 cfg 也能生效。
	stallTimeout func() time.Duration
}

// newUpgrader 构造升级状态机。
func newUpgrader(cfg *config.Config) *upgrader {
	u := &upgrader{}
	if cfg != nil {
		u.stallTimeout = func() time.Duration { return cfg.UpgradeStallTimeout }
	}
	return u
}

// upgradeStallTimeout 返回停滞看门狗阈值；未配置（0）时回落到默认值。
func (a *API) upgradeStallTimeout() time.Duration {
	if a != nil && a.cfg != nil && a.cfg.UpgradeStallTimeout > 0 {
		return a.cfg.UpgradeStallTimeout
	}
	return config.DefaultUpgradeStallTimeout
}

// upgradeStallTimeoutOrDefault 是 upgrader 侧的同一套回落逻辑（状态快照计算用）。
func (u *upgrader) upgradeStallTimeoutOrDefault() time.Duration {
	if u != nil && u.stallTimeout != nil {
		if d := u.stallTimeout(); d > 0 {
			return d
		}
	}
	return config.DefaultUpgradeStallTimeout
}

// applyRequest 是 POST /system/update/apply 的请求体。
type applyRequest struct {
	Version    string `json:"version"`
	AllowMajor bool   `json:"allow_major"`
}

// handleApplyUpdate 处理 POST /api/v1/system/update/apply（仅 admin）。
func (a *API) handleApplyUpdate(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.UpgradeEnabled {
		writeError(w, http.StatusForbidden, codeForbidden,
			"控制端自升级已禁用（LEADSTACK_UPGRADE_ENABLED=false）")
		return
	}
	if reason := platformUpgradeUnsupported(); reason != "" {
		writeError(w, http.StatusForbidden, codeForbidden, reason)
		return
	}
	var req applyRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "请求体格式错误: "+err.Error())
		return
	}
	target := strings.TrimSpace(req.Version)
	if target == "" {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "version 不能为空")
		return
	}

	// 并发保护：同一时刻只允许一个升级。
	if !a.upgrader.begin() {
		writeError(w, http.StatusConflict, codeConflict, "已有升级正在进行，请稍后再试")
		return
	}
	job := &upgradeJob{
		JobID: uuid.NewString(), Phase: "validating", TargetVersion: target,
		FromVersion: a.version, StartedAt: a.nowMS(), PhaseStartedAt: a.nowMS(),
	}
	a.upgrader.setJob(job)

	info := a.updates.Get(r.Context(), false)
	if info.Error != "" && info.Latest == "" {
		// 缓存里没有任何可用信息时强制再查一次（避免用户刚点升级就失败）。
		info = a.updates.Get(r.Context(), true)
	}
	asset, err := a.pickAsset(info, target)
	if err != nil {
		a.upgrader.finish(job, err)
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}
	if err := a.validateTargetVersion(target, req.AllowMajor); err != nil {
		a.upgrader.finish(job, err)
		writeError(w, http.StatusBadRequest, codeInvalidArgument, err.Error())
		return
	}

	a.logger.Info("开始升级控制端", "from", a.version, "to", target, "job_id", job.JobID,
		"backup", true, "schema_changed", info.SchemaChanged)
	a.auditManual(r, "system.upgrade_start", "system", "",
		fmt.Sprintf(`{"from":%q,"to":%q,"job_id":%q,"schema_changed":%t}`,
			a.version, target, job.JobID, info.SchemaChanged))

	// 后台执行；HTTP 立即返回 202，让前端能持续轮询 status。
	// panic 必须被兜住：否则整个控制端进程会被一个升级协程带走，
	// 且 running 会永久为 true，之后所有 apply/upload 都 409。
	go a.runUpgradeGuarded(job, func() {
		a.runUpgrade(job, asset, info.SchemaChanged, os.Args)
	})

	// 注意：不能把 job 指针直接序列化——runUpgrade 的 goroutine 正在并发写它，
	// json 编码会与那些写入构成数据竞争。getJob() 在锁内做值拷贝，返回安全快照。
	writeData(w, http.StatusAccepted, map[string]any{"job_id": job.JobID, "status": a.upgrader.getJob()})
}

// handleUpdateStatus 处理 GET /api/v1/system/update/status。
func (a *API) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	job := a.upgrader.getJob()
	payload := map[string]any{
		"current_version": a.version,
		"upgrade_dir":     a.cfg.UpgradeDir(),
		"running":         a.upgrader.isRunning(),
		// 判停滞的阈值，前端据此把 phase_elapsed_s 展示成「已停滞 N 秒（上限 M 秒）」。
		"stall_timeout_s": int64(a.upgradeStallTimeout().Seconds()),
	}
	if job != nil {
		payload["job"] = job
	}
	if state, err := ReadUpgradeState(upgradeStatePath(a.cfg.DataDir)); err == nil && state != nil {
		payload["pending_state"] = state
	}
	payload["history"] = ReadUpgradeHistory(a.cfg.DataDir, 10)
	writeData(w, http.StatusOK, payload)
}

// runUpgradeGuarded 在后台协程里执行一次升级：panic 兜底 + 阶段停滞看门狗。
//
// panic 兜底：升级链路涉及 tar 解包、文件替换、exec，任何一处 panic 若逃逸都会
// 直接崩掉控制端进程；这里 recover 后把任务置为失败并释放并发锁（finish），
// 保证「升级失败」而不是「整个服务消失」。
// 看门狗：每个阶段开始时刷新 PhaseStartedAt，超过 cfg.UpgradeStallTimeout 没有推进
// 就判定停滞失败。stop 在协程正常返回时关闭，避免看门狗在测试/失败路径上泄漏。
func (a *API) runUpgradeGuarded(job *upgradeJob, fn func()) {
	if job == nil || fn == nil {
		return
	}
	stop := make(chan struct{})
	defer close(stop)
	defer func() {
		rv := recover()
		if rv == nil {
			return
		}
		stack := string(debug.Stack())
		a.logger.Error("升级协程 panic", "job_id", job.JobID, "panic", rv, "stack", stack)
		a.failUpgrade(job, "internal", fmt.Errorf("升级协程异常退出: %v", rv))
	}()
	go a.watchUpgradeStall(job, stop)
	fn()
}

// watchUpgradeStall 是阶段停滞看门狗：阶段超时未推进就把任务判失败并释放并发锁。
//
// 判定周期取 min(timeout/3, 30s)：既能在超时后尽快发现，又不会把小阈值放大成忙轮询。
// stop 关闭（升级协程返回）时立即退出；任务终态（Done 或 success/failed/rolled_back）
// 或 job 已被新任务替换时也退出。exec 阶段进程马上被替换，看门狗正常来不及触发。
func (a *API) watchUpgradeStall(job *upgradeJob, stop <-chan struct{}) {
	if job == nil {
		return
	}
	timeout := a.upgradeStallTimeout()
	interval := timeout / 3
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		cur := a.upgrader.getJob()
		if cur == nil || cur.JobID != job.JobID || cur.Done || isUpgradeTerminalPhase(cur.Phase) {
			return
		}
		if cur.PhaseStartedAt <= 0 {
			continue
		}
		elapsed := a.nowMS() - cur.PhaseStartedAt
		if elapsed > timeout.Milliseconds() {
			// failUpgrade → finish 会把 running 置回 false，否则用户之后再点升级永远 409。
			a.failUpgrade(job, "stalled",
				fmt.Errorf("升级在阶段 %s 停滞超过 %s，已判定失败", cur.Phase, timeout))
			return
		}
	}
}

// isUpgradeTerminalPhase 判断阶段名是否已是终态。
func isUpgradeTerminalPhase(phase string) bool {
	switch phase {
	case "success", "failed", "rolled_back":
		return true
	default:
		return false
	}
}

// isFinished 判断该 job 是否已被判定结束（例如停滞看门狗已判失败）。
//
// 看门狗判失败后会立刻释放并发锁，但原协程可能还阻塞在网络调用里；
// 收尾阶段执行前用它确认「这个任务还没被别人判死」，避免用户在界面看到失败之后
// 进程仍然把二进制替换掉。
func (u *upgrader) isFinished(job *upgradeJob) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.job != nil && u.job.JobID == job.JobID && u.job.Done
}

// runUpgrade 执行契约 51.3 的严格流程：校验 → 备份 → 下载 → 校验和 → 解压 → 标记 → A/B 替换 → spawn watchdog → exec。
func (a *API) runUpgrade(job *upgradeJob, asset UpdateAsset, schemaChanged bool, execArgs []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	fail := func(phase string, err error) { a.failUpgrade(job, phase, err) }

	// 1) 强制备份：失败即中止，绝不替换二进制（硬约束）。
	backupInfo, err := a.prepareUpgradeBackup(ctx, job)
	if err != nil {
		fail("backup", err)
		return
	}

	// 2) 下载 + 校验 sha256。
	a.upgrader.setPhase(job, "download")
	archivePath, usedURL, err := a.downloadReleaseAsset(ctx, asset, job.TargetVersion)
	if err != nil {
		fail("download", err)
		return
	}
	a.upgrader.setPhase(job, "verify_checksum")
	if err := a.verifyAssetChecksum(ctx, asset, usedURL, archivePath); err != nil {
		fail("verify_checksum", err)
		return
	}

	// 3) 解压取二进制。
	a.upgrader.setPhase(job, "extract")
	newExe, err := a.extractBinary(archivePath, job.TargetVersion)
	if err != nil {
		fail("extract", err)
		return
	}

	// 4)~6) 写升级标记 → A/B 替换 → spawn watchdog → exec。
	// 看门狗可能已经把本任务判失败（例如某阶段卡死后又被 ctx 超时唤醒），
	// 此时绝不能继续替换二进制。
	if a.upgrader.isFinished(job) {
		a.logger.Warn("升级任务已被判定结束，放弃替换二进制", "job_id", job.JobID)
		return
	}
	a.restartUpgrade(job, backupInfo, newExe, schemaChanged, execArgs)
}

// failUpgrade 结束一次失败的升级：置 phase、落 job 终态、写日志与审计。
//
// 下载路径与上传路径共用，保证两条链路的失败语义（审计字段、日志文案）一致。
func (a *API) failUpgrade(job *upgradeJob, phase string, err error) {
	a.upgrader.setPhase(job, phase)
	a.upgrader.finish(job, err)
	a.logger.Warn("升级中止", "phase", phase, "err", err, "job_id", job.JobID)
	a.auditSystem("system.upgrade_start",
		fmt.Sprintf(`{"from":%q,"to":%q,"job_id":%q,"aborted":true,"phase":%q,"error":%q}`,
			job.FromVersion, job.TargetVersion, job.JobID, phase, err.Error()))
}

// prepareUpgradeBackup 执行「升级前强制备份」：失败即中止，绝不替换二进制（硬约束）。
//
// 返回的 *BackupInfo 会写进 watchdog 的升级标记，回退时据此恢复数据。
func (a *API) prepareUpgradeBackup(ctx context.Context, job *upgradeJob) (*BackupInfo, error) {
	a.upgrader.setPhase(job, "backup")
	if a.backups == nil {
		return nil, errors.New("备份模块未启用，无法在升级前备份")
	}
	// 升级只需要回退数据库/主密钥/known_hosts；制品目录可能非常大，且升级不会修改它。
	// 把制品一起打包会让“正在备份当前版本”阶段卡住数分钟甚至触发停滞看门狗。
	started := time.Now()
	a.logger.Info("升级前备份开始（不含制品目录）", "job_id", job.JobID)
	backupCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	backupInfo, err := a.backups.Create(backupCtx, false)
	if err != nil {
		return nil, fmt.Errorf("升级前备份失败（已中止升级）：%w", err)
	}
	a.upgrader.setBackupFile(job, backupInfo.Name)
	a.logger.Info("升级前备份完成", "backup", backupInfo.Name, "size_bytes", backupInfo.SizeBytes,
		"duration_ms", time.Since(started).Milliseconds())
	return backupInfo, nil
}

// restartUpgrade 进入「写标记 → swap → spawn watchdog → exec」收尾阶段。
//
// 单独抽一层是为了给单测留注入点：真实执行会把测试进程自己换成新二进制，
// 用例通过 a.upgradeRestart 把执行截断在备份之后（生产路径钩子恒为 nil）。
func (a *API) restartUpgrade(job *upgradeJob, backupInfo *BackupInfo, newExe string, schemaChanged bool, execArgs []string) {
	if a.upgradeRestart != nil {
		a.upgradeRestart(job, backupInfo, newExe, schemaChanged, execArgs)
		return
	}
	a.applyAndRestart(job, backupInfo, newExe, schemaChanged, execArgs)
}

// applyAndRestart 写升级标记 → A/B 替换 → spawn watchdog → exec。
//
// 下载路径（runUpgrade）与上传路径（runUploadUpgrade）共用本函数：phase 名称、
// 日志文案、失败回滚行为对两条链路必须逐字一致（verify_upgrade.sh 依赖 phase 序列）。
func (a *API) applyAndRestart(job *upgradeJob, backupInfo *BackupInfo, newExe string, schemaChanged bool, execArgs []string) {
	// 上传路径没有下载路径末尾那次 isFinished 检查：备份耗时超过停滞阈值时，
	// 看门狗会先把任务判失败并释放并发锁，而本函数随后仍可能被调用。
	// 用户已经看到「失败」之后绝不能再写升级标记或替换二进制，否则会出现
	// 「界面显示失败、进程却换成了新版本」的不可解释状态。
	if a.upgrader.isFinished(job) {
		a.logger.Warn("升级任务已被判定结束，放弃进入替换阶段", "job_id", job.JobID)
		return
	}
	fail := func(phase string, err error) { a.failUpgrade(job, phase, err) }

	// 4) 写升级标记（watchdog 与新进程自检共用）。
	a.upgrader.setPhase(job, "prepare")
	exe, err := os.Executable()
	if err != nil {
		fail("prepare", fmt.Errorf("定位当前可执行文件失败: %w", err))
		return
	}
	if err := ensureUpgradeDirWritable(exe); err != nil {
		fail("prepare", err)
		return
	}
	timeout := a.cfg.UpgradeRollbackTimeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	state := &UpgradeState{
		TargetVersion: job.TargetVersion,
		FromVersion:   job.FromVersion,
		PrevExe:       exe + upgradePrevSuffix,
		NewExe:        exe,
		BackupFile:    upgradeBackupPath(a.cfg.BackupDir, backupInfo.Name),
		SchemaChanged: schemaChanged,
		StartedAt:     a.nowMS(),
		Deadline:      a.nowMS() + timeout.Milliseconds(),
		Args:          execArgs,
		DataDir:       a.cfg.DataDir,
		ActiveListen:  a.activeListen,
	}
	statePath := upgradeStatePath(a.cfg.DataDir)
	if err := WriteUpgradeState(statePath, state); err != nil {
		fail("prepare", err)
		return
	}
	a.upgrader.setSchemaChanged(job, schemaChanged)

	// 5) A/B 替换（同一文件系统 rename，原子）。
	a.upgrader.setPhase(job, "swap")
	if err := swapExecutable(exe, newExe); err != nil {
		_ = RemoveUpgradeState(statePath)
		fail("swap", err)
		return
	}

	// 6) spawn 独立 watchdog，然后 exec。
	//
	// 关键细节：watchdog **必须从 <exe>.prev（旧版本）启动**，
	// 不能用 os.Executable() —— 此时 <exe> 已经是新版本，若子进程在 exec 前
	// 恰逢文件被 rename，它会 exec 到"新版本"（可能就是那个会崩溃的二进制），
	// watchdog 一起死掉，回退就没人做了。用 .prev 是确定性的。
	a.upgrader.setPhase(job, "spawn_watchdog")
	pid, err := spawnUpgradeWatchdog(exe+upgradePrevSuffix, a.cfg.DataDir, statePath, state)
	if err != nil {
		// watchdog 没起来：立刻把二进制换回去，避免无人看管的新版本在跑。
		_ = rollbackExecutable(exe)
		_ = RemoveUpgradeState(statePath)
		fail("spawn_watchdog", fmt.Errorf("启动升级 watchdog 失败（已回滚二进制）：%w", err))
		return
	}
	state.WatchdogPID = pid
	_ = WriteUpgradeState(statePath, state)
	a.logger.Info("升级 watchdog 已启动，即将切换到新版本",
		"watchdog_pid", pid, "target", job.TargetVersion, "deadline_ms", timeout.Milliseconds())

	a.upgrader.setPhase(job, "exec")
	a.logger.Warn("控制端即将切换到新版本", "from", job.FromVersion, "to", job.TargetVersion,
		"backup", backupInfo.Name, "watchdog_pid", pid)

	// 给 HTTP 响应/日志一点落盘时间再 exec。
	time.Sleep(500 * time.Millisecond)
	// argv[0] 必须是可执行文件路径，否则新进程的 os.Args[0] 会变成别的参数（导致启动异常）。
	argv := []string{exe}
	if len(execArgs) > 1 {
		argv = append(argv, execArgs[1:]...)
	}
	if err := execSelf(exe, argv); err != nil {
		_ = rollbackExecutable(exe)
		_ = RemoveUpgradeState(statePath)
		fail("exec", fmt.Errorf("切换可执行文件失败（已回滚）：%w", err))
	}
	// exec 成功时不会走到这里。
}

// pickAsset 为当前平台挑选下载产物。
func (a *API) pickAsset(info UpdateInfo, target string) (UpdateAsset, error) {
	if info.Latest != "" && info.Latest != target {
		return UpdateAsset{}, fmt.Errorf("目标版本 %s 与最新版本 %s 不一致，请先刷新更新信息", target, info.Latest)
	}
	for _, asset := range info.Assets {
		if asset.OS != runtime.GOOS || asset.Arch != runtime.GOARCH {
			continue
		}
		// 兜底：即便上游缓存里混入了 agent 包或非归档，也不当作控制端升级源。
		// 名字为空的历史缓存（早期版本写入）保持兼容，不做判定。
		if asset.Name != "" {
			if _, _, ok := classifyAsset(asset.Name); !ok {
				continue
			}
		}
		return asset, nil
	}
	return UpdateAsset{}, fmt.Errorf("发行版中没有适用于当前平台 %s/%s 的产物", runtime.GOOS, runtime.GOARCH)
}

// validateTargetVersion 校验版本可升级性（含大版本跳跃限制）。
func (a *API) validateTargetVersion(target string, allowMajor bool) error {
	cand, err := ParseSemver(target)
	if err != nil {
		return err
	}
	cur, err := ParseSemver(a.version)
	if err != nil {
		return nil // 当前版本非语义化（dev）：允许升级
	}
	if cand.Compare(cur) <= 0 {
		return fmt.Errorf("目标版本 %s 不高于当前版本 %s", target, a.version)
	}
	if cand.Major != cur.Major && !allowMajor {
		return fmt.Errorf("不允许跨大版本升级（%d → %d）：如确认需要，请在请求中显式传 allow_major=true",
			cur.Major, cand.Major)
	}
	return nil
}

// downloadReleaseAsset 下载产物到 <data_dir>/upgrade/<version>.tar.gz（临时文件 + 原子 rename）。
//
// 主地址失败时自动尝试 FallbackURL（GitHub ↔ Gitee 同名资产），
// 返回实际使用的 URL，后续 checksums.txt 必须从同一源取，避免跨源校验错配。
func (a *API) downloadReleaseAsset(ctx context.Context, asset UpdateAsset, version string) (string, string, error) {
	dir := a.cfg.UpgradeDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", "", fmt.Errorf("创建升级目录失败: %w", err)
	}
	safeVersion := strings.NewReplacer("/", "_", "..", "_").Replace(version)
	dst := filepath.Join(dir, safeVersion+".tar.gz")

	urls := []string{asset.URL}
	if fallback := strings.TrimSpace(asset.FallbackURL); fallback != "" && fallback != asset.URL {
		urls = append(urls, fallback)
	}
	var errs []string
	for _, rawURL := range urls {
		written, err := a.downloadURLTo(ctx, rawURL, dst)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", rawURL, err))
			if len(urls) > 1 {
				a.logger.Warn("升级包下载失败，尝试备用镜像", "url", rawURL, "err", err)
			}
			continue
		}
		a.logger.Info("升级包已下载", "path", dst, "bytes", written, "url", rawURL)
		return dst, rawURL, nil
	}
	return "", "", fmt.Errorf("下载升级包失败（已尝试 %d 个源）：%s", len(urls), strings.Join(errs, "；"))
}

// downloadMinBytesPerSec / downloadSpeedWindow：GitHub 慢于该速度时主动中断，
// 让 downloadReleaseAsset 立即切到 Gitee，而不是挂在 10 分钟整体超时上。
const (
	downloadMinBytesPerSec = 64 << 10
	downloadSpeedWindow    = 5 * time.Second
)

type slowDownloadGuard struct {
	r         io.Reader
	lastAt    time.Time
	lastBytes int64
	total     int64
}

func (r *slowDownloadGuard) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.total += int64(n)
	now := time.Now()
	if r.lastAt.IsZero() {
		r.lastAt = now
		return n, err
	}
	if now.Sub(r.lastAt) >= downloadSpeedWindow {
		delta := r.total - r.lastBytes
		bps := float64(delta) / now.Sub(r.lastAt).Seconds()
		r.lastAt = now
		r.lastBytes = r.total
		if bps < downloadMinBytesPerSec {
			return n, fmt.Errorf("下载速度过慢（%.0f KiB/s，低于 %d KiB/s），切换备用源", bps/1024, downloadMinBytesPerSec/1024)
		}
	}
	return n, err
}

// downloadURLTo 下载单个 URL 到目标路径：临时文件 + 原子 rename，失败不留半截文件。
func (a *API) downloadURLTo(ctx context.Context, rawURL, dst string) (int64, error) {
	tmp := dst + ".tmp"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, fmt.Errorf("构造下载请求失败: %w", err)
	}
	req.Header.Set("User-Agent", "leadstack-updater")
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return 0, fmt.Errorf("下载失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	file, err := os.Create(tmp)
	if err != nil {
		return 0, fmt.Errorf("创建临时文件失败: %w", err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(tmp)
	}()
	written, err := io.Copy(file, &slowDownloadGuard{r: resp.Body})
	if err != nil {
		return 0, fmt.Errorf("写入升级包失败: %w", err)
	}
	if err := file.Sync(); err != nil {
		return 0, fmt.Errorf("同步升级包失败: %w", err)
	}
	if err := file.Close(); err != nil {
		return 0, fmt.Errorf("关闭升级包失败: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return 0, fmt.Errorf("落盘升级包失败: %w", err)
	}
	return written, nil
}

// verifyAssetChecksum 下载 checksums.txt 并校验升级包的 sha256。
func (a *API) verifyAssetChecksum(ctx context.Context, asset UpdateAsset, assetURL, archivePath string) error {
	checksumsURL := checksumsURLFor(UpdateAsset{URL: assetURL})
	if checksumsURL == "" {
		return errors.New("发行版缺少 checksums.txt，无法校验升级包完整性（已中止）")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return fmt.Errorf("构造校验和请求失败: %w", err)
	}
	req.Header.Set("User-Agent", "leadstack-updater")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载 checksums.txt 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 checksums.txt 失败：HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取 checksums.txt 失败: %w", err)
	}
	want := lookupChecksum(string(raw), filepath.Base(assetURL))
	if want == "" {
		// 有些项目用 asset.Name 作为键。
		if asset.Name != "" {
			want = lookupChecksum(string(raw), asset.Name)
		}
	}
	if want == "" {
		return fmt.Errorf("checksums.txt 中找不到 %s 的校验和（已中止）", filepath.Base(assetURL))
	}
	got, err := fileSHA256(archivePath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("升级包校验失败：期望 %s，实际 %s（文件可能被篡改或下载不完整）", want, got)
	}
	return nil
}

// checksumsURLFor 推导 checksums.txt 的地址（与 asset 同目录）。
func checksumsURLFor(asset UpdateAsset) string {
	idx := strings.LastIndex(asset.URL, "/")
	if idx <= 0 {
		return ""
	}
	return asset.URL[:idx+1] + upgradeChecksumsName
}

// lookupChecksum 在 checksums.txt 里查找某个文件名的 sha256。
func lookupChecksum(content, filename string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename || filepath.Base(name) == filename {
			return fields[0]
		}
	}
	return ""
}

// fileSHA256 计算文件 sha256（十六进制小写）。
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("打开文件 %s 失败: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("读取文件 %s 失败: %w", path, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// extractBinary 从 tar.gz 中解出 leadstack 可执行文件。
func (a *API) extractBinary(archivePath, version string) (string, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return "", fmt.Errorf("打开升级包失败: %w", err)
	}
	defer func() { _ = file.Close() }()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("解压升级包失败: %w", err)
	}
	defer func() { _ = gz.Close() }()

	if err := os.MkdirAll(a.cfg.UpgradeDir(), 0o750); err != nil {
		return "", fmt.Errorf("创建升级目录失败: %w", err)
	}
	safeVersion := strings.NewReplacer("/", "_", "..", "_").Replace(version)
	dst := filepath.Join(a.cfg.UpgradeDir(), "leadstack-"+safeVersion)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", fmt.Errorf("创建新二进制失败: %w", err)
	}
	succeeded := false
	defer func() {
		_ = out.Close()
		if !succeeded {
			_ = os.Remove(dst) // 失败路径清理；成功则由调用方持有该文件
		}
	}()

	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("遍历升级包失败: %w", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.Base(header.Name)
		if name != "leadstack" && name != "leadstack.exe" {
			continue
		}
		if _, err := io.Copy(out, io.LimitReader(reader, 200<<20)); err != nil {
			return "", fmt.Errorf("写出新二进制失败: %w", err)
		}
		if err := out.Sync(); err != nil {
			return "", fmt.Errorf("同步新二进制失败: %w", err)
		}
		if err := out.Close(); err != nil {
			return "", fmt.Errorf("关闭新二进制失败: %w", err)
		}
		if err := os.Chmod(dst, 0o755); err != nil {
			return "", fmt.Errorf("设置可执行权限失败: %w", err)
		}
		if !isExecutable(dst) {
			return "", fmt.Errorf("升级包中的 leadstack 不是可执行文件（已中止）")
		}
		succeeded = true
		return dst, nil
	}
	return "", errors.New("升级包里没有找到 leadstack 可执行文件（已中止）")
}

// isExecutable 判断文件是否可执行。
func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// upgradeBackupPath 把备份名解析成绝对路径。
func upgradeBackupPath(backupDir, name string) string {
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(backupDir, name)
}

// ------------------------------------------------ upgrader 状态机 ------------------------------------------------

// begin 标记开始（已有升级在跑时返回 false）。
func (u *upgrader) begin() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.running {
		return false
	}
	u.running = true
	return true
}

// setJob 记录当前任务。
func (u *upgrader) setJob(job *upgradeJob) {
	u.mu.Lock()
	u.job = job
	u.mu.Unlock()
}

// setPhase 更新阶段。
// setBackupFile 在锁内更新升级前备份文件名。
// 注意：job 指针同时被状态接口读取（getJob 在锁内做值拷贝），
// 因此所有对 job 字段的写入都必须走这些 setter，不能直接赋值。
func (u *upgrader) setBackupFile(job *upgradeJob, name string) {
	u.mu.Lock()
	if u.job != nil && u.job.JobID == job.JobID {
		u.job.BackupFile = name
	}
	u.mu.Unlock()
}

// setSchemaChanged 在锁内更新「本次升级是否包含数据库迁移」。
func (u *upgrader) setSchemaChanged(job *upgradeJob, changed bool) {
	u.mu.Lock()
	if u.job != nil && u.job.JobID == job.JobID {
		u.job.SchemaChanged = changed
	}
	u.mu.Unlock()
}

func (u *upgrader) setPhase(job *upgradeJob, phase string) {
	u.mu.Lock()
	// Done 之后 phase 是给用户看的终态证据（finish 之后可能还有迟到的收尾调用），
	// 不允许被后续 setPhase 改写——否则 stalled/error 会与真实结局不一致。
	if u.job != nil && u.job.JobID == job.JobID && !u.job.Done {
		u.job.Phase = phase
		u.job.PhaseStartedAt = time.Now().UnixMilli()
	}
	u.mu.Unlock()
}

// finish 结束任务（置 done 并记录错误）。
func (u *upgrader) finish(job *upgradeJob, cause error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.job != nil && u.job.JobID == job.JobID {
		now := time.Now().UnixMilli()
		u.job.FinishedAt = &now
		u.job.Done = true
		if cause != nil {
			u.job.Error = cause.Error()
		}
	}
	u.running = false
}

// getJob 返回当前任务快照（锁内值拷贝，调用方不可写，避免与升级协程竞态）。
//
// 快照附加两个只读派生字段：
//   - phase_elapsed_s：当前阶段已耗时（秒）；
//   - stalled：疑似停滞预警。阶段耗时 × upgradeStallWarnRatio > 停滞超时即置 true，
//     给前端提前告警；真正的失败判定由 watchUpgradeStall 用完整超时完成。
func (u *upgrader) getJob() *upgradeJob {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.job == nil {
		return nil
	}
	copied := *u.job
	copied.PhaseElapsedS = 0
	copied.Stalled = false
	if copied.PhaseStartedAt > 0 {
		elapsedMS := time.Now().UnixMilli() - copied.PhaseStartedAt
		if elapsedMS < 0 {
			elapsedMS = 0
		}
		copied.PhaseElapsedS = elapsedMS / 1000
		// 已判失败（如停滞看门狗置的 phase=stalled）的终态任务也要如实显示停滞，
		// 但 Done 之后不再按耗时增长继续升级预警。
		copied.Stalled = copied.Phase == "stalled" ||
			(!copied.Done && elapsedMS*upgradeStallWarnRatio > u.upgradeStallTimeoutOrDefault().Milliseconds())
	}
	return &copied
}

// isRunning 返回是否有升级在跑。
func (u *upgrader) isRunning() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

// ------------------------------------------------ 新进程自检 ------------------------------------------------

// SelfCheckResult 是新进程自检的结果。
type SelfCheckResult struct {
	Passed          bool   `json:"passed"`
	IntegrityOK     bool   `json:"integrity_ok"`
	SchemaVersion   int    `json:"schema_version"`
	SchemaOK        bool   `json:"schema_ok"`
	DataDirWritable bool   `json:"data_dir_writable"`
	Message         string `json:"message"`
}

// RunUpgradeSelfCheck 在新进程启动并监听成功后执行自检（契约 51.3）。
//
// 全部通过 → 删除 state.json（watchdog 据此认定成功）；任一失败 → 返回 Passed=false，
// 调用方应退出进程，让 watchdog 回退到旧版本（含数据恢复）。
//
// 这里用独立只读连接查库（不依赖调用方已打开的 store），因此可以在"开库之前"或"开库之后"安全调用。
func RunUpgradeSelfCheck(ctx context.Context, dbPath, dataDir string, supportedSchema int) (*SelfCheckResult, *UpgradeState, error) {
	statePath := upgradeStatePath(dataDir)
	state, err := ReadUpgradeState(statePath)
	if err != nil {
		return nil, nil, err
	}
	if state == nil {
		return nil, nil, nil // 没有待确认的升级
	}
	result := &SelfCheckResult{}

	db, derr := sql.Open("sqlite", dbPath)
	if derr != nil {
		result.Message = fmt.Sprintf("打开数据库失败: %v", derr)
	} else {
		defer func() { _ = db.Close() }()
		checkCtx, cancel := context.WithTimeout(ctx, upgradeSelfCheckTimeout)
		defer cancel()

		// 1) PRAGMA quick_check
		// 升级自检在启动路径上，不能对超大数据库做全量 integrity_check：
		// 它可能超过 watchdog 窗口，被误判为新版本启动失败并触发回退。
		// quick_check 仍会扫描数据页，只是不校验索引一致性，足够作为启动自检。
		var integrity string
		if qerr := db.QueryRowContext(checkCtx, "PRAGMA quick_check").Scan(&integrity); qerr != nil {
			result.Message = fmt.Sprintf("数据库完整性检查执行失败: %v", qerr)
		} else if !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
			result.Message = fmt.Sprintf("数据库完整性检查未通过: %s", integrity)
		} else {
			result.IntegrityOK = true
		}

		// 2) schema 版本 == 本二进制支持版本
		var version int
		if qerr := db.QueryRowContext(checkCtx,
			"SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version); qerr != nil {
			if result.Message == "" {
				result.Message = fmt.Sprintf("读取 schema 版本失败: %v", qerr)
			}
		} else {
			result.SchemaVersion = version
			if supportedSchema > 0 && version != supportedSchema {
				if result.Message == "" {
					result.Message = fmt.Sprintf("schema 版本不匹配：库里 %d，本二进制支持 %d", version, supportedSchema)
				}
			} else {
				result.SchemaOK = true
			}
		}
	}

	// 3) 数据目录可写
	probe := filepath.Join(dataDir, ".upgrade-selfcheck")
	if werr := os.WriteFile(probe, []byte("ok"), 0o600); werr != nil {
		if result.Message == "" {
			result.Message = fmt.Sprintf("数据目录不可写: %v", werr)
		}
	} else {
		_ = os.Remove(probe)
		result.DataDirWritable = true
	}

	result.Passed = result.IntegrityOK && result.SchemaOK && result.DataDirWritable
	if result.Passed {
		if rerr := RemoveUpgradeState(statePath); rerr != nil {
			return result, state, rerr
		}
	}
	return result, state, nil
}

// auditSystem 记录一条系统动作审计（无 HTTP 请求上下文时使用）。
func (a *API) auditSystem(action, detail string) {
	if a == nil {
		return
	}
	resourceType := "system"
	a.writeAudit(&store.AuditLog{
		TS: a.nowMS(), Actor: "system", Action: action,
		ResourceType: &resourceType, Detail: &detail,
	})
}

// AuditUpgradeSuccess 记录升级成功审计（新进程自检通过后调用）。
func (a *API) AuditUpgradeSuccess(from, to string) {
	if a == nil {
		return
	}
	detail := fmt.Sprintf(`{"from":%q,"to":%q,"confirmed":true}`, from, to)
	resourceType := "system"
	a.writeAudit(&store.AuditLog{
		TS: a.nowMS(), Actor: "system", Action: "system.upgrade_success",
		ResourceType: &resourceType, Detail: &detail,
	})
}

// 保证 encoding/json 与 strconv 的引用（供未来的状态序列化扩展）。
var _ = json.Marshal
var _ = strconv.Itoa
