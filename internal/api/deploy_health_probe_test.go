package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maliang/leadstack/internal/deploy"
	"github.com/maliang/leadstack/internal/store"
	"github.com/maliang/leadstack/pkg/protocol"
)

// fakeHealthProber 记录下发参数并按预设返回结果。
type fakeHealthProber struct {
	calls []probeCall
	// res 是每次调用的返回值；resFn 可按调用序号覆盖（重试场景）。
	res   healthProbeOutcome
	resFn func(n int) healthProbeOutcome
}

type probeCall struct {
	serverID string
	url      string
}

func (f *fakeHealthProber) ProbeHTTP(_ context.Context, serverID, url string) healthProbeOutcome {
	f.calls = append(f.calls, probeCall{serverID: serverID, url: url})
	if f.resFn != nil {
		return f.resFn(len(f.calls))
	}
	return f.res
}

// fakeDeployRunner 是 DeployRunner 的替身（SSH 通道用）。
type fakeDeployRunner struct {
	stdout, stderr string
	exitCode       int
	err            error
	cmds           []string
}

func (r *fakeDeployRunner) Run(_ context.Context, _ string, command string, _ int,
	_ func(stream, chunk string)) (string, string, int, error) {
	r.cmds = append(r.cmds, command)
	return r.stdout, r.stderr, r.exitCode, r.err
}

// fakeHealthDispatcher 是 agent 任务下发探测能力的替身。
type fakeHealthDispatcher struct {
	reqs []protocol.ProbeRequest
	res  protocol.ProbeResult
	err  error
}

func (d *fakeHealthDispatcher) Probe(_ context.Context, _ string, req protocol.ProbeRequest) (protocol.ProbeResult, error) {
	d.reqs = append(d.reqs, req)
	return d.res, d.err
}

// TestHealthCheckLoopbackProbesOnTarget 覆盖验收 1：选「本机回环」后探测由目标机发出，
// 地址与日志都是 127.0.0.1（控制端不会打到自己的 127.0.0.1）。
func TestHealthCheckLoopbackProbesOnTarget(t *testing.T) {
	path := "/healthz"
	port := 18080
	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, OK: true, StatusCode: 200}}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeLoopback
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	f.orch.runRelease(context.Background(), f.rel.ID)

	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusSuccess {
		t.Fatalf("探测通过应发布成功，实际 %s（%s）", run.Status, derefStr(run.Message))
	}
	if len(prober.calls) != 1 {
		t.Fatalf("目标机探测应执行 1 次，实际 %d", len(prober.calls))
	}
	if want := "http://127.0.0.1:18080/healthz"; prober.calls[0].url != want {
		t.Fatalf("探测地址 = %q，期望 %q", prober.calls[0].url, want)
	}
	if prober.calls[0].serverID != f.server.ID {
		t.Fatalf("探测应下发到目标服务器 %s，实际 %s", f.server.ID, prober.calls[0].serverID)
	}
	logs := runLogText(t, f.env, f.runID)
	if !strings.Contains(logs, "健康检查（目标机 127.0.0.1）http://127.0.0.1:18080/healthz") {
		t.Fatalf("日志应写明探测位置与地址: %q", logs)
	}
}

// TestHealthCheckCustomHostProbesOnTarget 覆盖验收 2：自定义主机按该主机探测（仍在目标机执行）。
func TestHealthCheckCustomHostProbesOnTarget(t *testing.T) {
	path := "/up"
	port := 9000
	host := "10.1.2.3"
	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, OK: true, StatusCode: 200}}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeCustom
		app.HealthcheckProbeHost = &host
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	f.orch.runRelease(context.Background(), f.rel.ID)

	if len(prober.calls) != 1 {
		t.Fatalf("目标机探测应执行 1 次，实际 %d", len(prober.calls))
	}
	if want := "http://10.1.2.3:9000/up"; prober.calls[0].url != want {
		t.Fatalf("探测地址 = %q，期望 %q", prober.calls[0].url, want)
	}
	logs := runLogText(t, f.env, f.runID)
	if !strings.Contains(logs, "健康检查（目标机 10.1.2.3）") {
		t.Fatalf("日志应写明探测位置: %q", logs)
	}
}

// TestHealthCheckServerProbeStaysControlPlane 覆盖验收 7：server 模式（旧数据默认）行为不变，
// 仍由控制端直连服务器地址，不经过目标机探测通道。
func TestHealthCheckServerProbeStaysControlPlane(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	path := "/healthz"
	port := portOf(t, srv.URL)
	// 目标机探测通道即使可用也不应被调用（server 模式由控制端直连）。
	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, OK: true}}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	f.orch.runRelease(context.Background(), f.rel.ID)

	if hits == 0 {
		t.Fatal("server 模式应由控制端直连探测（没有收到请求）")
	}
	if len(prober.calls) != 0 {
		t.Fatalf("server 模式不应调用目标机探测通道，实际 %d 次", len(prober.calls))
	}
	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusSuccess {
		t.Fatalf("探测通过应发布成功，实际 %s（%s）", run.Status, derefStr(run.Message))
	}
	logs := runLogText(t, f.env, f.runID)
	if !strings.Contains(logs, "健康检查（服务器地址 127.0.0.1）") {
		t.Fatalf("日志应写明 server 模式的探测位置: %q", logs)
	}
}

// TestHealthCheckProbeNotExecutedDoesNotRollback 覆盖验收 6：探测无法执行时留痕、判失败、
// **不自动回滚**（回滚解决不了缺 curl，还会破坏已成功的变更）。
func TestHealthCheckProbeNotExecutedDoesNotRollback(t *testing.T) {
	path := "/healthz"
	port := 18080
	prober := &fakeHealthProber{res: healthProbeNotExecuted("目标机没有可用的 curl 命令（退出码 127）")}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeLoopback
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	f.orch.runRelease(context.Background(), f.rel.ID)

	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusFailed {
		t.Fatalf("探测未执行应判失败，实际 %s", run.Status)
	}
	if run.FailedStep == nil || *run.FailedStep != deploy.StepHealthCheck {
		t.Fatalf("失败步骤应为 %s，实际 %v", deploy.StepHealthCheck, run.FailedStep)
	}
	if run.Message == nil || !strings.Contains(*run.Message, "未执行") ||
		!strings.Contains(*run.Message, "curl") {
		t.Fatalf("失败信息应说明「未执行」与具体原因: %v", run.Message)
	}
	// 只应有原本的一次部署计划，不能多出回滚计划。
	if len(f.runner.plans) != 1 {
		t.Fatalf("探测未执行不应自动回滚，实际执行了 %d 个计划", len(f.runner.plans))
	}
	logs := runLogText(t, f.env, f.runID)
	if !strings.Contains(logs, "健康检查未执行") || !strings.Contains(logs, "不自动回滚") {
		t.Fatalf("日志应明确「未执行」且不自动回滚: %q", logs)
	}
}

// TestHealthCheckTarget500RollsBack 覆盖验收 5：探测返回 500 → 判失败并回滚（语义不变）。
func TestHealthCheckTarget500RollsBack(t *testing.T) {
	saved := healthProbeTotalTimeout
	healthProbeTotalTimeout = 50 * time.Millisecond
	t.Cleanup(func() { healthProbeTotalTimeout = saved })

	path := "/healthz"
	port := 18080
	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, StatusCode: 500,
		Reason: "健康检查返回 HTTP 500（期望 2xx）"}}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeLoopback
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	f.orch.runRelease(context.Background(), f.rel.ID)

	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusFailed {
		t.Fatalf("500 应判失败，实际 %s", run.Status)
	}
	if run.Message == nil || !strings.Contains(*run.Message, "500") {
		t.Fatalf("失败文案应带状态码: %v", run.Message)
	}
	if len(f.runner.plans) < 2 {
		t.Fatalf("500 应触发回滚计划，实际计划数 %d", len(f.runner.plans))
	}
	if len(prober.calls) < 2 {
		t.Fatalf("5xx 应轮询重试，实际只探测了 %d 次", len(prober.calls))
	}
}

// TestHealthCheckTarget4xxNoRetry 覆盖 R4：4xx 是确定性结果，立即判失败，不重试到预算耗尽。
func TestHealthCheckTarget4xxNoRetry(t *testing.T) {
	saved := healthProbeTotalTimeout
	healthProbeTotalTimeout = 30 * time.Second
	t.Cleanup(func() { healthProbeTotalTimeout = saved })

	path := "/healthz"
	port := 18080
	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, StatusCode: 404,
		Reason: "健康检查返回 HTTP 404（期望 2xx）"}}

	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeLoopback
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}, func(o *DeployOrchestratorOptions) { o.HealthProber = prober })
	start := time.Now()
	f.orch.runRelease(context.Background(), f.rel.ID)

	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("4xx 不应重试到预算耗尽（实测 %s）", elapsed)
	}
	if len(prober.calls) != 1 {
		t.Fatalf("4xx 应只探测 1 次，实际 %d", len(prober.calls))
	}
}

// TestHealthCheckProberMissingIsNotExecuted 覆盖「通道未装配」：判失败并说明，不自动回滚。
func TestHealthCheckProberMissingIsNotExecuted(t *testing.T) {
	path := "/healthz"
	port := 18080
	f := newBuiltinFixture(t, func(app *store.App) {
		app.HealthcheckProbe = store.HealthProbeLoopback
		app.HealthcheckPath = &path
		app.HealthcheckPort = &port
	}) // 不注入 HealthProber → prober 为 nil
	f.orch.runRelease(context.Background(), f.rel.ID)

	run, err := f.env.st.GetReleaseRun(context.Background(), f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusFailed {
		t.Fatalf("通道缺失应判失败，实际 %s", run.Status)
	}
	if run.Message == nil || !strings.Contains(*run.Message, "未执行") {
		t.Fatalf("失败文案应说明未执行: %v", run.Message)
	}
	if len(f.runner.plans) != 1 {
		t.Fatalf("通道缺失不应回滚，实际计划数 %d", len(f.runner.plans))
	}
}

// TestDeployHealthProberViaSSH 覆盖 SSH 通道：curl 缺失 → 未执行；2xx → 通过；非 2xx → 失败。
func TestDeployHealthProberViaSSH(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	sshSrv := &store.Server{ID: "srv-ssh", Name: "ssh", Host: "10.0.0.5", Port: 22,
		Mode: store.ModeSSH, Status: "online", CreatedAt: store.NowMS()}
	if err := env.st.CreateServer(ctx, sshSrv); err != nil {
		t.Fatalf("创建服务器失败: %v", err)
	}
	const url = "http://127.0.0.1:8080/healthz"

	cases := []struct {
		name        string
		stdout      string
		stderr      string
		exitCode    int
		err         error
		wantExecute bool
		wantOK      bool
		wantStatus  int
		wantReason  string
	}{
		{name: "2xx 通过", stdout: "200", wantExecute: true, wantOK: true, wantStatus: 200},
		{name: "500 失败", stdout: "500", wantExecute: true, wantStatus: 500, wantReason: "HTTP 500"},
		{name: "无 curl", stderr: "sh: line 1: curl: command not found", exitCode: 127,
			wantExecute: false, wantReason: "curl"},
		{name: "连接失败", stderr: "curl: (7) Failed to connect to 127.0.0.1 port 8080", exitCode: 7,
			wantExecute: true, wantReason: "退出码 7"},
		{name: "SSH 传输失败", err: errors.New("dial tcp: connection refused"),
			wantExecute: false, wantReason: "SSH"},
		{name: "输出不可解析", stdout: "oops", wantExecute: true, wantReason: "状态码"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeDeployRunner{stdout: tc.stdout, stderr: tc.stderr, exitCode: tc.exitCode, err: tc.err}
			p := &deployHealthProber{st: env.st, runner: runner, logger: env.api.logger}
			got := p.ProbeHTTP(ctx, sshSrv.ID, url)
			if got.Executed != tc.wantExecute {
				t.Fatalf("Executed = %v，期望 %v（reason=%q）", got.Executed, tc.wantExecute, got.Reason)
			}
			if got.OK != tc.wantOK {
				t.Fatalf("OK = %v，期望 %v（reason=%q）", got.OK, tc.wantOK, got.Reason)
			}
			if tc.wantStatus != 0 && got.StatusCode != tc.wantStatus {
				t.Fatalf("StatusCode = %d，期望 %d", got.StatusCode, tc.wantStatus)
			}
			if tc.wantReason != "" && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q，应包含 %q", got.Reason, tc.wantReason)
			}
			if len(runner.cmds) != 1 {
				t.Fatalf("SSH 通道应执行 1 条命令，实际 %d", len(runner.cmds))
			}
			cmd := runner.cmds[0]
			if !strings.Contains(cmd, "curl") || !strings.Contains(cmd, url) {
				t.Fatalf("命令应包含 curl 与探测地址: %q", cmd)
			}
			// 目标机 shell 里的代理变量必须清掉，否则探测地址会被代理改写。
			if !strings.Contains(cmd, "http_proxy=") || !strings.Contains(cmd, "https_proxy=") {
				t.Fatalf("命令应显式清空代理变量: %q", cmd)
			}
		})
	}
}

// TestDeployHealthProberViaAgent 覆盖 agent 通道：复用 job.probe 下发 http 探测（无新增协议字段）。
func TestDeployHealthProberViaAgent(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	agentSrv := &store.Server{ID: "srv-agent", Name: "agent", Host: "10.0.0.6", Port: 0,
		Mode: store.ModeAgent, Status: "online", CreatedAt: store.NowMS()}
	if err := env.st.CreateServer(ctx, agentSrv); err != nil {
		t.Fatalf("创建服务器失败: %v", err)
	}
	disp := &fakeHealthDispatcher{res: protocol.ProbeResult{OK: false, StatusCode: 503,
		Message: "健康检查返回 HTTP 503（期望 2xx）"}}
	p := &deployHealthProber{st: env.st, agent: disp, logger: env.api.logger}

	got := p.ProbeHTTP(ctx, agentSrv.ID, "http://127.0.0.1:8080/healthz")
	if len(disp.reqs) != 1 {
		t.Fatalf("agent 通道应下发 1 次探测，实际 %d", len(disp.reqs))
	}
	req := disp.reqs[0]
	if req.Kind != "http" || req.Target != "http://127.0.0.1:8080/healthz" || req.TimeoutS != healthProbeTimeoutS {
		t.Fatalf("下发的探测请求不符: %+v", req)
	}
	if !got.Executed || got.OK || got.StatusCode != 503 {
		t.Fatalf("agent 探测结果映射不符: %+v", got)
	}

	// 下发失败 = 探测未执行（不是目标服务故障）。
	dispErr := &fakeHealthDispatcher{err: errors.New("agent 离线")}
	p2 := &deployHealthProber{st: env.st, agent: dispErr, logger: env.api.logger}
	res := p2.ProbeHTTP(ctx, agentSrv.ID, "http://127.0.0.1:8080/healthz")
	if res.Executed {
		t.Fatalf("下发失败应记为未执行: %+v", res)
	}
}

// TestBaotaHealthCheckProbesOnTarget 覆盖宝塔通道的目标机探测：
// 通道本身只有面板 API（没有独立 SSH 客户端），探测按该服务器的接入方式执行。
// 这里同时覆盖「healthcheck_port 为空回退 site_port」。
func TestBaotaHealthCheckProbesOnTarget(t *testing.T) {
	f := newBaotaFixture(t, store.AppProviderBaota)
	ctx := context.Background()

	path := "/healthz"
	probe := store.HealthProbeLoopback
	if err := f.env.st.UpdateAppSite(ctx, f.app.ID, nil, nil, nil, &path, nil); err != nil {
		t.Fatalf("写入健康检查路径失败: %v", err)
	}
	if err := f.env.st.UpdateAppProbe(ctx, f.app.ID, &probe, nil); err != nil {
		t.Fatalf("写入探测位置失败: %v", err)
	}

	prober := &fakeHealthProber{res: healthProbeOutcome{Executed: true, OK: true, StatusCode: 200}}
	f.orch.prober = prober
	f.orch.runRelease(ctx, f.rel.ID)

	run, err := f.env.st.GetReleaseRun(ctx, f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusSuccess {
		t.Fatalf("探测通过应成功，实际 %s（%s）", run.Status, derefStr(run.Message))
	}
	if len(prober.calls) != 1 {
		t.Fatalf("目标机探测应执行 1 次，实际 %d", len(prober.calls))
	}
	// healthcheck_port 为空 → 回退 site_port（宝塔夹具里是 8080）。
	if want := "http://127.0.0.1:8080/healthz"; prober.calls[0].url != want {
		t.Fatalf("探测地址 = %q，期望 %q", prober.calls[0].url, want)
	}
	logs := runLogText(t, f.env, "run-baota")
	if !strings.Contains(logs, "健康检查（目标机 127.0.0.1）http://127.0.0.1:8080/healthz") {
		t.Fatalf("日志应写明探测位置与地址: %q", logs)
	}
}

// TestBaotaHealthCheckNotExecutedDoesNotRollback 覆盖宝塔通道的「探测未执行」语义：
// 判失败、留痕，但**不**用备份 zip 覆盖回去。
func TestBaotaHealthCheckNotExecutedDoesNotRollback(t *testing.T) {
	f := newBaotaFixture(t, store.AppProviderBaota)
	ctx := context.Background()

	path := "/healthz"
	probe := store.HealthProbeLoopback
	if err := f.env.st.UpdateAppSite(ctx, f.app.ID, nil, nil, nil, &path, nil); err != nil {
		t.Fatalf("写入健康检查路径失败: %v", err)
	}
	if err := f.env.st.UpdateAppProbe(ctx, f.app.ID, &probe, nil); err != nil {
		t.Fatalf("写入探测位置失败: %v", err)
	}

	f.orch.prober = &fakeHealthProber{res: healthProbeNotExecuted("目标机没有可用的 curl 命令（退出码 127）")}
	f.orch.runRelease(ctx, f.rel.ID)

	run, err := f.env.st.GetReleaseRun(ctx, f.rel.ID, f.server.ID)
	if err != nil {
		t.Fatalf("读取发布任务失败: %v", err)
	}
	if run.Status != store.ReleaseStatusFailed {
		t.Fatalf("探测未执行应判失败，实际 %s", run.Status)
	}
	if run.Message == nil || !strings.Contains(*run.Message, "未执行") {
		t.Fatalf("失败文案应说明未执行: %v", run.Message)
	}
	// 成功路径只有一次解压（发布制品）；出现第二次说明触发了回滚。
	unzips := 0
	for _, call := range f.panel.snapshot() {
		if strings.HasPrefix(call, "unzip:") {
			unzips++
		}
	}
	if unzips != 1 {
		t.Fatalf("探测未执行不应回滚，解压次数 = %d，调用序列 = %v", unzips, f.panel.snapshot())
	}
	logs := runLogText(t, f.env, "run-baota")
	if !strings.Contains(logs, "健康检查未执行") || !strings.Contains(logs, "不自动回滚") {
		t.Fatalf("日志应明确未执行且不自动回滚: %q", logs)
	}
}
