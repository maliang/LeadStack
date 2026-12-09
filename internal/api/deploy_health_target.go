package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/maliang/leadstack/internal/store"
)

// 探测位置相关的解析与校验（迁移 0021）。
//
// 本文件是**唯一**的地址解析来源：GET /apps/{id} 的只读展示字段 healthcheck_target
// 与发布时的真实探测都调用 resolveHealthTarget，避免前后端/两条通道各写一套
// 地址拼接与端口回退逻辑（端口回退写错一次就是一次误判回滚）。

// loopbackHost 是「本机回环」探测使用的主机。
const loopbackHost = "127.0.0.1"

// maxProbeHostLen 是自定义探测主机的长度上限（DNS 名最长 253）。
const maxProbeHostLen = 253

// probeHostPattern 约束自定义探测主机：主机名或点分 IPv4 形态
// （IPv4 也会被 net.ParseIP 先接住；这里挡住的是非法字符）。
var probeHostPattern = regexp.MustCompile(
	`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// healthTargetSpec 是健康检查的生效目标（API 展示与探测执行共用）。
type healthTargetSpec struct {
	Probe string // server / loopback / custom
	Host  string
	Port  int
	Path  string
}

// Usable 判断是否可以发起探测：主机、端口、路径缺任一都跳过并留痕。
func (t healthTargetSpec) Usable() bool {
	return t.Host != "" && t.Port > 0 && t.Path != ""
}

// OnTarget 判断该探测是否由目标机发出（loopback / custom）。
//
// server 模式保持迁移前的语义：地址就是「服务器接入地址」，由控制端直连探测
// ——目标机访问自己的公网地址常被 hairpin NAT 挡住，改到目标机会把正常发布判成失败。
func (t healthTargetSpec) OnTarget() bool {
	return t.Probe == store.HealthProbeLoopback || t.Probe == store.HealthProbeCustom
}

// URL 返回实际请求地址（无法解析时为空串）。
func (t healthTargetSpec) URL() string {
	if !t.Usable() {
		return ""
	}
	return "http://" + hostPort(t.Host, t.Port) + t.Path
}

// LogLabel 是发布日志里的探测位置描述，例如「目标机 127.0.0.1」。
func (t healthTargetSpec) LogLabel() string {
	switch t.Probe {
	case store.HealthProbeLoopback:
		return "目标机 " + loopbackHost
	case store.HealthProbeCustom:
		return "目标机 " + t.Host
	default:
		return "服务器地址 " + t.Host
	}
}

// hostPort 拼接 host:port；IPv6 库里已存方括号（如 [fd00::10]），直接拼即可。
func hostPort(host string, port int) string {
	if strings.HasPrefix(host, "[") {
		return host + ":" + strconv.Itoa(port)
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// normalizeHealthProbeMode 把库里的值归一成三种探测位置之一（未知值按 server）。
func normalizeHealthProbeMode(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case store.HealthProbeLoopback:
		return store.HealthProbeLoopback
	case store.HealthProbeCustom:
		return store.HealthProbeCustom
	default:
		return store.HealthProbeServer
	}
}

// normalizeProbePatch 把 PATCH 的三态值转成落库值。
//
// nil（显式 null）或空串 = 清空，回到默认 server；有值必须是 server/loopback/custom。
func normalizeProbePatch(value *string) (string, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return store.HealthProbeServer, nil
	}
	switch v := strings.ToLower(strings.TrimSpace(*value)); v {
	case store.HealthProbeServer, store.HealthProbeLoopback, store.HealthProbeCustom:
		return v, nil
	default:
		return "", fmt.Errorf(
			"healthcheck_probe 只能是 server（服务器地址）、loopback（本机回环）或 custom（自定义主机），收到 %q", *value)
	}
}

// normalizeProbeHost 校验并规整自定义探测主机。
//
// 只接受主机名 / IPv4 / 方括号 IPv6；协议、路径、查询串、端口、空白一律拒绝并说明原因，
// 因为这些错误拼到最后都会变成「探测连不上」，用户很难看出是自己填错了。
// 空串表示清空（返回空串、无错误），是否为 custom 必填由调用方判断。
func normalizeProbeHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", nil
	}
	if strings.ContainsAny(host, " \t\r\n") {
		return "", errors.New("healthcheck_probe_host 不能包含空白字符")
	}
	if strings.Contains(host, "://") {
		return "", errors.New("healthcheck_probe_host 只填主机，不要带协议（去掉 http:// 或 https://）")
	}
	if strings.ContainsAny(host, "/?#") {
		return "", errors.New("healthcheck_probe_host 只填主机，不要带路径（/）或查询串（?、#）")
	}
	if strings.Contains(host, "@") {
		return "", errors.New("healthcheck_probe_host 只填主机，不能包含用户名（@）")
	}
	if strings.HasPrefix(host, "[") {
		if !strings.HasSuffix(host, "]") {
			return "", errors.New("IPv6 地址需要用方括号整体包裹，例如 [fd00::10]")
		}
		// 方括号里只能是 IPv6；[1.2.3.4] 这种写法直接拒绝，避免协议栈行为不一致。
		inner := host[1 : len(host)-1]
		ip := net.ParseIP(inner)
		if ip == nil || ip.To4() != nil {
			return "", fmt.Errorf("healthcheck_probe_host 不是合法的 IPv6 地址: %s", host)
		}
		return "[" + ip.String() + "]", nil
	}
	if strings.Contains(host, ":") {
		if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
			return "", fmt.Errorf("IPv6 地址需要用方括号包裹: [%s]", host)
		}
		return "", errors.New("healthcheck_probe_host 不能带端口（端口由 healthcheck_port 决定，为空则用 site_port）")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	if len(host) > maxProbeHostLen || !probeHostPattern.MatchString(host) {
		return "", fmt.Errorf("healthcheck_probe_host 不是合法的主机名: %s", host)
	}
	return strings.ToLower(host), nil
}

// healthPortOf 解析探测端口：healthcheck_port 优先，其次 site_port；都为 0 表示未配置。
func healthPortOf(app *store.App) int {
	if app == nil {
		return 0
	}
	if app.HealthcheckPort != nil && *app.HealthcheckPort > 0 {
		return *app.HealthcheckPort
	}
	if app.SitePort != nil && *app.SitePort > 0 {
		return *app.SitePort
	}
	return 0
}

// resolveHealthTarget 解析健康检查的生效目标（**单一实现**，展示与执行共用）。
//
// serverHost 是本次发布的目标服务器地址；为空表示当前上下文没有目标服务器
// （例如应用从未发布过），此时 server 模式的 Host/URL 留空，界面据此展示「发布后生效」。
func resolveHealthTarget(app *store.App, serverHost string) healthTargetSpec {
	spec := healthTargetSpec{Probe: store.HealthProbeServer}
	if app == nil {
		return spec
	}
	spec.Probe = normalizeHealthProbeMode(app.HealthcheckProbe)
	if path := strings.TrimSpace(derefStr(app.HealthcheckPath)); path != "" {
		spec.Path = normalizeHealthPath(path)
	}
	spec.Port = healthPortOf(app)
	switch spec.Probe {
	case store.HealthProbeLoopback:
		spec.Host = loopbackHost
	case store.HealthProbeCustom:
		spec.Host = strings.TrimSpace(derefStr(app.HealthcheckProbeHost))
	default:
		spec.Probe = store.HealthProbeServer
		spec.Host = strings.TrimSpace(serverHost)
	}
	return spec
}

// resolveAppProbePatch 把 PATCH 里的探测位置三态字段规整成落库值。
//
// 返回值中的 nil 表示「这个字段不改」；空串表示清空（probe 回 server、host 落 NULL）。
// 「custom 必须有主机」按**合并后**的结果判定：只改 probe、只改 host、或两个都改都要能拦住。
func resolveAppProbePatch(app store.App, probePatch, hostPatch patchString) (probe, host *string, err error) {
	effectiveProbe := normalizeHealthProbeMode(app.HealthcheckProbe)
	if probePatch.Set {
		v, perr := normalizeProbePatch(probePatch.Value)
		if perr != nil {
			return nil, nil, perr
		}
		effectiveProbe = v
		probe = &v
	}
	effectiveHost := strings.TrimSpace(derefStr(app.HealthcheckProbeHost))
	if hostPatch.Set {
		raw := ""
		if hostPatch.Value != nil {
			raw = *hostPatch.Value
		}
		v, herr := normalizeProbeHost(raw)
		if herr != nil {
			return nil, nil, herr
		}
		effectiveHost = v
		host = &v
	}
	if effectiveProbe == store.HealthProbeCustom && effectiveHost == "" {
		return nil, nil, errors.New(
			"选「自定义主机」时必须填写 healthcheck_probe_host（只填主机，端口由 healthcheck_port 决定，为空则用 site_port）")
	}
	return probe, host, nil
}

// healthcheckTargetPayload 是应用详情/列表里的只读计算字段，供界面直接展示生效地址。
type healthcheckTargetPayload struct {
	Probe string `json:"probe"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
	Path  string `json:"path"`
	URL   string `json:"url"`
	// OnTarget 表示这次探测由目标机发出（loopback / custom）；server 由控制端直连。
	OnTarget bool `json:"on_target"`
}

// healthcheckTargetOf 构造只读展示字段。
//
// server 模式需要目标服务器地址：应用本身不绑定服务器，这里取**最近一次发布**的目标
// 服务器（多台时取 host 字典序第一台，保证响应稳定）；从未发布过则 host/url 为空。
func (a *API) healthcheckTargetOf(ctx context.Context, app store.App) *healthcheckTargetPayload {
	serverHost := ""
	if normalizeHealthProbeMode(app.HealthcheckProbe) == store.HealthProbeServer {
		hosts, err := a.st.LatestReleaseServerHosts(ctx, app.ID)
		if err != nil {
			// 展示字段不能因为一次查询失败让整个详情 500：退化成「未解析」。
			a.logger.Warn("解析健康检查目标服务器失败", "app_id", app.ID, "err", err)
		} else if len(hosts) > 0 {
			serverHost = hosts[0]
		}
	}
	spec := resolveHealthTarget(&app, serverHost)
	return &healthcheckTargetPayload{
		Probe:    spec.Probe,
		Host:     spec.Host,
		Port:     spec.Port,
		Path:     spec.Path,
		URL:      spec.URL(),
		OnTarget: spec.OnTarget(),
	}
}
