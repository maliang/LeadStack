package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/maliang/leadstack/internal/checker"
	"github.com/maliang/leadstack/internal/store"
	"github.com/maliang/leadstack/pkg/protocol"
)

// 目标机健康检查（探测位置 loopback / custom 时使用）。
//
// 三条部署通道各自的「在目标机上发一次 HTTP GET」实现方式：
//   - agent 接入 → 复用现成的目标机代检能力（job.probe，agent 本机原生执行，目标机不需要 curl）；
//   - 纯 SSH    → 通过 SSH 执行 curl；
//   - 宝塔站点  → 通道本身只有面板 API，没有独立 SSH 客户端，按该服务器的接入方式
//     走上面两条（与 builtin 一致）。

// healthProbeTimeoutS 是单次探测的超时（与 curl -m / 控制端 waitHTTPHealthy 的 5s 对齐）。
const healthProbeTimeoutS = 5

// healthProbeTotalTimeout 是探测的轮询总预算（与 waitHTTPHealthy 一致）；
// 提成变量只为测试能把它调小，生产值不变。
var healthProbeTotalTimeout = baotaHealthTimeout

// healthProbeOutcome 是一次目标机探测的结果。
type healthProbeOutcome struct {
	// Executed 为 false 表示探测**根本没有执行**（通道不可用、目标机没有 curl、下发失败）。
	// 这种失败不自动回滚：回滚解决不了缺 curl，还会破坏已经成功的变更。
	Executed bool
	OK       bool
	// StatusCode 非 0 表示拿到了 HTTP 响应。
	StatusCode int
	Reason     string
}

// healthProber 在目标机上执行一次 HTTP 探测（测试可注入替身）。
type healthProber interface {
	ProbeHTTP(ctx context.Context, serverID, url string) healthProbeOutcome
}

// healthProbeDispatcher 是 agent 任务下发通道的探测能力（jobs.Dispatcher 实现，
// 与 checker.AgentProber 用的是同一个 protocol.ProbeRequest，不新增协议字段）。
type healthProbeDispatcher interface {
	Probe(ctx context.Context, serverID string, req protocol.ProbeRequest) (protocol.ProbeResult, error)
}

// deployHealthProber 按服务器接入方式选择目标机探测通道。
type deployHealthProber struct {
	st     *store.Store
	agent  healthProbeDispatcher
	runner DeployRunner
	logger *slog.Logger
}

// 编译期确认接口实现。
var _ healthProber = (*deployHealthProber)(nil)

// ProbeHTTP 在目标机上对 url 发起一次 GET。
func (p *deployHealthProber) ProbeHTTP(ctx context.Context, serverID, url string) healthProbeOutcome {
	out := p.probe(ctx, serverID, url)
	if p.logger != nil {
		p.logger.Debug("目标机健康检查完成", "server_id", serverID, "url", url,
			"executed", out.Executed, "ok", out.OK, "status_code", out.StatusCode, "reason", out.Reason)
	}
	return out
}

// probe 按服务器接入方式把探测下到目标机。
func (p *deployHealthProber) probe(ctx context.Context, serverID, url string) healthProbeOutcome {
	srv, err := p.st.GetServer(ctx, serverID)
	if err != nil {
		return healthProbeNotExecuted("读取服务器 %s 失败: %v", serverID, err)
	}
	if srv.Mode == store.ModeAgent {
		return p.viaAgent(ctx, serverID, url)
	}
	return p.viaSSH(ctx, serverID, url)
}

// viaAgent 把探测下发给目标机上的 agent 原生执行（目标机无需 curl，也不需要开入向端口）。
func (p *deployHealthProber) viaAgent(ctx context.Context, serverID, url string) healthProbeOutcome {
	if p.agent == nil {
		return healthProbeNotExecuted("agent 任务下发通道未启用，无法在目标机执行探测")
	}
	res, err := p.agent.Probe(ctx, serverID, protocol.ProbeRequest{
		Kind:     string(checker.KindHTTP),
		Target:   url,
		TimeoutS: healthProbeTimeoutS,
	})
	if err != nil {
		return healthProbeNotExecuted("agent 代检下发失败: %v", err)
	}
	out := healthProbeOutcome{Executed: true, OK: res.OK, StatusCode: res.StatusCode, Reason: res.Message}
	if !out.OK && out.Reason == "" {
		out.Reason = "健康检查未通过"
	}
	return out
}

// viaSSH 通过 SSH 在目标机上执行 curl（探测必须由目标机发出，127.0.0.1 才有意义）。
func (p *deployHealthProber) viaSSH(ctx context.Context, serverID, url string) healthProbeOutcome {
	if p.runner == nil {
		return healthProbeNotExecuted("SSH 执行通道未启用，无法在目标机执行探测")
	}
	// 显式清空代理变量：目标机 shell 里若有 http_proxy，curl 会去连代理，
	// 结果既不是目标服务的真实状态，也会把「探测位置」这件事变成假的。
	cmd := fmt.Sprintf(
		"http_proxy= https_proxy= HTTP_PROXY= HTTPS_PROXY= curl -s -o /dev/null -w '%%{http_code}' -m %d %s",
		healthProbeTimeoutS, shellQuote(url))
	stdout, stderr, exitCode, err := p.runner.Run(ctx, serverID, cmd, healthProbeTimeoutS+10, nil)
	if err != nil {
		return healthProbeNotExecuted("SSH 通道执行失败: %v", err)
	}
	stderrText := firstLine(strings.TrimSpace(stderr))
	if exitCode == 127 || exitCode == 126 || isCommandMissing(stderrText) {
		return healthProbeNotExecuted("目标机没有可用的 curl 命令（退出码 %d）%s", exitCode, suffix(stderrText))
	}
	if exitCode != 0 {
		reason := fmt.Sprintf("curl 退出码 %d", exitCode)
		if stderrText != "" {
			reason += "：" + stderrText
		}
		// curl 7 = 连接失败，28 = 超时：都属于「已经执行过、目标服务不可用」，用于触发自动回滚。
		return healthProbeOutcome{Executed: true, Reason: reason}
	}
	code, perr := strconv.Atoi(firstLine(strings.TrimSpace(stdout)))
	if perr != nil || code == 0 {
		return healthProbeOutcome{
			Executed: true,
			Reason:   fmt.Sprintf("无法解析目标机返回的 HTTP 状态码: %q", strings.TrimSpace(stdout)),
		}
	}
	if code >= 200 && code < 300 {
		return healthProbeOutcome{Executed: true, OK: true, StatusCode: code}
	}
	return healthProbeOutcome{
		Executed:   true,
		StatusCode: code,
		Reason:     fmt.Sprintf("健康检查返回 HTTP %d（期望 2xx）", code),
	}
}

// healthProbeNotExecuted 构造「探测未执行」的结果。
func healthProbeNotExecuted(format string, args ...any) healthProbeOutcome {
	return healthProbeOutcome{Executed: false, Reason: fmt.Sprintf(format, args...)}
}

// isCommandMissing 判断 shell 的「命令不存在」输出（不同发行版文案不同）。
func isCommandMissing(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "command not found") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(lower, "no such file")
}

// firstLine 取多行输出的第一行非空内容（curl/ssh 的报错常常是多行）。
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// suffix 把附注拼成「（...）」，空串时不加任何东西。
func suffix(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return "（" + text + "）"
}

// probeHealthWithRetry 按既有口径轮询目标机探测，直到 2xx 或总预算用尽。
//
// 判定口径与 waitHTTPHealthy 一致（R4）：2xx 健康；3xx/4xx 立即判不健康（重定向/鉴权页
// 重试没有意义）；5xx / 连接失败 / 超时按 1s 间隔重试到总预算。
// 「探测未执行」立即返回，不重试：缺 curl、通道不可用不会自己好。
func probeHealthWithRetry(ctx context.Context, prober healthProber, serverID, url string) healthProbeOutcome {
	deadline := time.Now().Add(healthProbeTotalTimeout)
	var last healthProbeOutcome
	for {
		res := prober.ProbeHTTP(ctx, serverID, url)
		if !res.Executed || res.OK {
			return res
		}
		last = res
		if res.StatusCode >= 300 && res.StatusCode < 500 {
			return res
		}
		if time.Now().After(deadline) {
			return last
		}
		select {
		case <-ctx.Done():
			return healthProbeOutcome{Executed: true, Reason: "健康检查被取消: " + ctx.Err().Error()}
		case <-time.After(time.Second):
		}
	}
}

// ------------------------------------------------ 部署后健康检查（两条通道共用） ------------------------------------------------

// 健康检查的结果分类：passed / skipped / failed / not_executed。
const (
	healthCheckPassed      = "passed"
	healthCheckSkipped     = "skipped"
	healthCheckFailed      = "failed"
	healthCheckNotExecuted = "not_executed"
)

// healthCheckResult 是一次部署后健康检查的结果。
type healthCheckResult struct {
	Status string
	Reason string
	// ConnectionFailure 表示「连不上」（用于附带排查 hint）。
	ConnectionFailure bool
}

// healthTargetFor 解析本次发布在指定服务器上的生效探测目标。
//
// server 模式只在需要时才读服务器（loopback/custom 不依赖它）。
func (o *deployOrchestrator) healthTargetFor(ctx context.Context, app *store.App, serverID string) (healthTargetSpec, error) {
	if normalizeHealthProbeMode(app.HealthcheckProbe) != store.HealthProbeServer {
		return resolveHealthTarget(app, ""), nil
	}
	srv, err := o.st.GetServer(ctx, serverID)
	if err != nil {
		return healthTargetSpec{}, err
	}
	return resolveHealthTarget(app, srv.Host), nil
}

// runHealthCheck 执行部署后健康检查：解析目标、写探测位置日志、按位置选通道。
//
// 跳过一律留痕（B-04/A4）：用户得看得出「这次发布根本没检查」。
func (o *deployOrchestrator) runHealthCheck(ctx context.Context, app *store.App, serverID string,
	logf func(stream, chunk string)) healthCheckResult {

	target, err := o.healthTargetFor(ctx, app, serverID)
	if err != nil {
		return healthCheckResult{Status: healthCheckFailed, Reason: "读取服务器失败: " + err.Error()}
	}
	if strings.TrimSpace(derefStr(app.HealthcheckPath)) == "" {
		logf("system", "跳过健康检查：未配置 healthcheck_path\n")
		return healthCheckResult{Status: healthCheckSkipped}
	}
	if target.Port <= 0 {
		logf("system", "跳过健康检查：healthcheck_port 与 site_port 均未配置\n")
		return healthCheckResult{Status: healthCheckSkipped}
	}
	if target.Host == "" {
		// 脏数据（custom 但主机为空）：不静默通过，也不回滚——这是配置问题。
		reason := "探测位置为自定义主机，但 healthcheck_probe_host 为空"
		logf("system", "探测未执行: "+reason+"（健康检查判失败，不自动回滚）\n")
		return healthCheckResult{Status: healthCheckNotExecuted, Reason: reason}
	}

	url := target.URL()
	logf("system", fmt.Sprintf("--- 健康检查（%s）%s ---\n", target.LogLabel(), url))

	// server 模式保持迁移前的语义：由控制端直连服务器接入地址。
	if !target.OnTarget() {
		if err := waitHTTPHealthy(ctx, url); err != nil {
			var hce *healthCheckError
			return healthCheckResult{
				Status:            healthCheckFailed,
				Reason:            healthCheckReason(err),
				ConnectionFailure: errors.As(err, &hce) && hce.isConnectionFailure(),
			}
		}
		logf("system", "健康检查通过\n")
		return healthCheckResult{Status: healthCheckPassed}
	}

	if o.prober == nil {
		return healthCheckResult{Status: healthCheckNotExecuted,
			Reason: "目标机探测通道未装配（控制端没有可用的 agent/SSH 执行通道）"}
	}
	res := probeHealthWithRetry(ctx, o.prober, serverID, url)
	if !res.Executed {
		return healthCheckResult{Status: healthCheckNotExecuted, Reason: res.Reason}
	}
	if res.OK {
		logf("system", "健康检查通过\n")
		return healthCheckResult{Status: healthCheckPassed}
	}
	return healthCheckResult{
		Status:            healthCheckFailed,
		Reason:            res.Reason,
		ConnectionFailure: res.StatusCode == 0,
	}
}
