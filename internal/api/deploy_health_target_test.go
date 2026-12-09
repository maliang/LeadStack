package api

import (
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

func intPtr(v int) *int          { return &v }
func strPtrVal(v string) *string { return &v }

// TestResolveHealthTargetMatrix 覆盖 server/loopback/custom × 端口回退的各种组合。
//
// 这个函数是唯一地址解析来源：API 展示与发布时探测都用它，所以矩阵必须钉死。
func TestResolveHealthTargetMatrix(t *testing.T) {
	cases := []struct {
		name     string
		app      store.App
		srvHost  string
		wantHost string
		wantPort int
		wantPath string
		wantURL  string
		onTarget bool
	}{
		{
			name:     "server 用服务器地址 + healthcheck_port",
			app:      store.App{HealthcheckPath: strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			srvHost:  "203.0.113.10",
			wantHost: "203.0.113.10", wantPort: 8080, wantPath: "/healthz",
			wantURL: "http://203.0.113.10:8080/healthz",
		},
		{
			name:     "server 端口回退 site_port",
			app:      store.App{HealthcheckPath: strPtrVal("/up"), SitePort: intPtr(3000)},
			srvHost:  "10.0.0.5",
			wantHost: "10.0.0.5", wantPort: 3000, wantPath: "/up",
			wantURL: "http://10.0.0.5:3000/up",
		},
		{
			name: "healthcheck_port 优先于 site_port",
			app: store.App{HealthcheckPath: strPtrVal("/h"), HealthcheckPort: intPtr(9000),
				SitePort: intPtr(80)},
			srvHost:  "10.0.0.5",
			wantHost: "10.0.0.5", wantPort: 9000, wantPath: "/h",
			wantURL: "http://10.0.0.5:9000/h",
		},
		{
			name: "loopback 忽略服务器地址，用 127.0.0.1",
			app: store.App{HealthcheckProbe: store.HealthProbeLoopback,
				HealthcheckPath: strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			srvHost:  "203.0.113.10",
			wantHost: "127.0.0.1", wantPort: 8080, wantPath: "/healthz",
			wantURL: "http://127.0.0.1:8080/healthz", onTarget: true,
		},
		{
			name: "loopback 端口回退 site_port",
			app: store.App{HealthcheckProbe: store.HealthProbeLoopback,
				HealthcheckPath: strPtrVal("/"), SitePort: intPtr(8081)},
			wantHost: "127.0.0.1", wantPort: 8081, wantPath: "/",
			wantURL: "http://127.0.0.1:8081/", onTarget: true,
		},
		{
			name: "custom 用自定义主机",
			app: store.App{HealthcheckProbe: store.HealthProbeCustom,
				HealthcheckProbeHost: strPtrVal("10.1.2.3"),
				HealthcheckPath:      strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			wantHost: "10.1.2.3", wantPort: 8080, wantPath: "/healthz",
			wantURL: "http://10.1.2.3:8080/healthz", onTarget: true,
		},
		{
			name: "custom 的方括号 IPv6 直接拼",
			app: store.App{HealthcheckProbe: store.HealthProbeCustom,
				HealthcheckProbeHost: strPtrVal("[fd00::10]"),
				HealthcheckPath:      strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			wantHost: "[fd00::10]", wantPort: 8080, wantPath: "/healthz",
			wantURL: "http://[fd00::10]:8080/healthz", onTarget: true,
		},
		{
			name: "custom 主机为空 → 不可用",
			app: store.App{HealthcheckProbe: store.HealthProbeCustom,
				HealthcheckPath: strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			wantPort: 8080, wantPath: "/healthz", wantURL: "", onTarget: true,
		},
		{
			name:     "路径为空 → 跳过（url 为空）",
			app:      store.App{HealthcheckPort: intPtr(8080)},
			srvHost:  "203.0.113.10",
			wantHost: "203.0.113.10", wantPort: 8080, wantURL: "",
		},
		{
			name:     "端口都为空 → 跳过（url 为空）",
			app:      store.App{HealthcheckPath: strPtrVal("/healthz")},
			srvHost:  "203.0.113.10",
			wantHost: "203.0.113.10", wantPort: 0, wantPath: "/healthz", wantURL: "",
		},
		{
			name:     "server 模式没有目标服务器 → host/url 为空",
			app:      store.App{HealthcheckPath: strPtrVal("/healthz"), HealthcheckPort: intPtr(8080)},
			srvHost:  "",
			wantPort: 8080, wantPath: "/healthz", wantURL: "",
		},
		{
			name:     "未知 probe 值按 server 处理（旧数据兜底）",
			app:      store.App{HealthcheckProbe: "bogus", HealthcheckPath: strPtrVal("/h"), HealthcheckPort: intPtr(1)},
			srvHost:  "1.2.3.4",
			wantHost: "1.2.3.4", wantPort: 1, wantPath: "/h", wantURL: "http://1.2.3.4:1/h",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := tc.app
			spec := resolveHealthTarget(&app, tc.srvHost)
			if spec.Host != tc.wantHost {
				t.Fatalf("host = %q，期望 %q", spec.Host, tc.wantHost)
			}
			if spec.Port != tc.wantPort {
				t.Fatalf("port = %d，期望 %d", spec.Port, tc.wantPort)
			}
			if spec.Path != tc.wantPath {
				t.Fatalf("path = %q，期望 %q", spec.Path, tc.wantPath)
			}
			if got := spec.URL(); got != tc.wantURL {
				t.Fatalf("url = %q，期望 %q", got, tc.wantURL)
			}
			if spec.OnTarget() != tc.onTarget {
				t.Fatalf("onTarget = %v，期望 %v", spec.OnTarget(), tc.onTarget)
			}
		})
	}
}

// TestNormalizeProbeHost 固化「非法主机必须说明具体原因」的文案口径。
func TestNormalizeProbeHost(t *testing.T) {
	ok := map[string]string{
		"10.1.2.3":          "10.1.2.3",
		" app.internal ":    "app.internal",
		"LOCALHOST":         "localhost",
		"api-1.example.com": "api-1.example.com",
		"[fd00::10]":        "[fd00::10]",
		"[::1]":             "[::1]",
	}
	for in, want := range ok {
		got, err := normalizeProbeHost(in)
		if err != nil {
			t.Fatalf("%q 应通过，实际报错: %v", in, err)
		}
		if got != want {
			t.Fatalf("%q 规整为 %q，期望 %q", in, got, want)
		}
	}

	// 空串 = 清空，不报错（是否为 custom 必填由调用方判断）。
	if got, err := normalizeProbeHost("  "); err != nil || got != "" {
		t.Fatalf("空串应清空且不报错: got=%q err=%v", got, err)
	}

	bad := map[string]string{
		"http://10.1.2.3":  "协议",
		"https://a.com/x":  "协议",
		"10.1.2.3:8080":    "端口",
		"app.io/healthz":   "路径",
		"a.com?x=1":        "路径",
		"a.com#frag":       "路径",
		"user@a.com":       "用户名",
		"has space":        "空白",
		"fd00::10":         "方括号",
		"[10.1.2.3]":       "IPv6",
		"[fd00::10":        "方括号",
		"-bad.example.com": "主机名",
	}
	for in, want := range bad {
		_, err := normalizeProbeHost(in)
		if err == nil {
			t.Fatalf("%q 应被拒绝", in)
		}
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%q 的报错应包含 %q，实际 %q", in, want, err.Error())
		}
	}
}

// TestNormalizeProbePatch 覆盖探测位置字段的三态与非法值。
func TestNormalizeProbePatch(t *testing.T) {
	if got, err := normalizeProbePatch(nil); err != nil || got != store.HealthProbeServer {
		t.Fatalf("显式 null 应回到 server: got=%q err=%v", got, err)
	}
	if got, err := normalizeProbePatch(strPtrVal("")); err != nil || got != store.HealthProbeServer {
		t.Fatalf("空串应回到 server: got=%q err=%v", got, err)
	}
	if got, err := normalizeProbePatch(strPtrVal(" LOOPBACK ")); err != nil || got != store.HealthProbeLoopback {
		t.Fatalf("loopback 应被接受并归一: got=%q err=%v", got, err)
	}
	if _, err := normalizeProbePatch(strPtrVal("target")); err == nil ||
		!strings.Contains(err.Error(), "只能是") || !strings.Contains(err.Error(), "custom") {
		t.Fatalf("非法探测位置应报错并列出可选值: %v", err)
	}
}

// TestHealthTargetLogLabel 固定日志里的探测位置写法（发布日志可读性验收点）。
func TestHealthTargetLogLabel(t *testing.T) {
	cases := map[string]string{
		store.HealthProbeServer:   "服务器地址 203.0.113.10",
		store.HealthProbeLoopback: "目标机 127.0.0.1",
		store.HealthProbeCustom:   "目标机 10.1.2.3",
	}
	apps := map[string]store.App{
		store.HealthProbeServer:   {HealthcheckPath: strPtrVal("/h"), HealthcheckPort: intPtr(80)},
		store.HealthProbeLoopback: {HealthcheckProbe: store.HealthProbeLoopback},
		store.HealthProbeCustom: {HealthcheckProbe: store.HealthProbeCustom,
			HealthcheckProbeHost: strPtrVal("10.1.2.3")},
	}
	for probe, want := range cases {
		app := apps[probe]
		spec := resolveHealthTarget(&app, "203.0.113.10")
		if got := spec.LogLabel(); got != want {
			t.Fatalf("%s 的日志标签 = %q，期望 %q", probe, got, want)
		}
	}
}
