package store

import (
	"context"
	"testing"
)

// TestAppProbeDefaultsAndUpdate 覆盖迁移 0020 的读写：
// 默认 server、可设 custom + 主机、清空回 server 且主机落 NULL。
func TestAppProbeDefaultsAndUpdate(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	app := &App{ID: "app-probe", Name: "探测位置", Slug: "probe", CreatedAt: NowMS()}
	if err := st.CreateApp(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	got, err := st.GetApp(ctx, app.ID)
	if err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if got.HealthcheckProbe != HealthProbeServer {
		t.Fatalf("默认探测位置应为 server，实际 %q", got.HealthcheckProbe)
	}
	if got.HealthcheckProbeHost != nil {
		t.Fatalf("默认不应有探测主机，实际 %q", *got.HealthcheckProbeHost)
	}

	probe := HealthProbeCustom
	host := "10.1.2.3"
	if err := st.UpdateAppProbe(ctx, app.ID, &probe, &host); err != nil {
		t.Fatalf("设置探测位置失败: %v", err)
	}
	got, err = st.GetApp(ctx, app.ID)
	if err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if got.HealthcheckProbe != HealthProbeCustom || got.HealthcheckProbeHost == nil ||
		*got.HealthcheckProbeHost != host {
		t.Fatalf("探测位置未写入: probe=%q host=%v", got.HealthcheckProbe, got.HealthcheckProbeHost)
	}

	// nil 表示不改：只清主机时探测位置保持不变。
	empty := ""
	if err := st.UpdateAppProbe(ctx, app.ID, nil, &empty); err != nil {
		t.Fatalf("清空主机失败: %v", err)
	}
	got, _ = st.GetApp(ctx, app.ID)
	if got.HealthcheckProbe != HealthProbeCustom {
		t.Fatalf("只清主机时 probe 不应变: %q", got.HealthcheckProbe)
	}
	if got.HealthcheckProbeHost != nil {
		t.Fatalf("主机应落 NULL，实际 %q", *got.HealthcheckProbeHost)
	}

	// 空串清空探测位置 → 回到默认 server。
	clear := ""
	if err := st.UpdateAppProbe(ctx, app.ID, &clear, nil); err != nil {
		t.Fatalf("清空探测位置失败: %v", err)
	}
	got, _ = st.GetApp(ctx, app.ID)
	if got.HealthcheckProbe != HealthProbeServer {
		t.Fatalf("清空后应回到 server，实际 %q", got.HealthcheckProbe)
	}
}

// TestAppProbeDefaultsForLegacyRows 覆盖验收 7：迁移前已存在的行（只写旧列）读回是默认 server。
func TestAppProbeDefaultsForLegacyRows(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// 模拟迁移前写入的行：不提供 healthcheck_probe / healthcheck_probe_host 两列。
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO apps (id, name, slug, created_at) VALUES (?, ?, ?, ?)`,
		"app-legacy", "历史应用", "legacy", NowMS()); err != nil {
		t.Fatalf("写入历史行失败: %v", err)
	}
	got, err := st.GetApp(ctx, "app-legacy")
	if err != nil {
		t.Fatalf("读取历史应用失败: %v", err)
	}
	if got.HealthcheckProbe != HealthProbeServer {
		t.Fatalf("历史行探测位置应为 server，实际 %q", got.HealthcheckProbe)
	}
	if got.HealthcheckProbeHost != nil {
		t.Fatalf("历史行不应有探测主机，实际 %q", *got.HealthcheckProbeHost)
	}
}

// TestLatestReleaseServerHosts 覆盖 GET /apps/{id} 解析「服务器地址」探测位置的数据来源。
func TestLatestReleaseServerHosts(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	app := &App{ID: "app-hosts", Name: "目标主机", Slug: "hosts", CreatedAt: NowMS()}
	if err := st.CreateApp(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	// 从未发布过 → 空（界面展示「发布后生效」）。
	hosts, err := st.LatestReleaseServerHosts(ctx, app.ID)
	if err != nil {
		t.Fatalf("查询目标主机失败: %v", err)
	}
	if len(hosts) != 0 {
		t.Fatalf("未发布过应返回空，实际 %v", hosts)
	}

	for _, srv := range []*Server{
		{ID: "srv-b", Name: "b", Host: "10.0.0.9", Mode: ModeSSH, CreatedAt: NowMS()},
		{ID: "srv-a", Name: "a", Host: "10.0.0.2", Mode: ModeSSH, CreatedAt: NowMS()},
	} {
		if err := st.CreateServer(ctx, srv); err != nil {
			t.Fatalf("创建服务器失败: %v", err)
		}
	}

	rel1 := &Release{ID: "rel-hosts-1", AppID: app.ID, TemplateID: "tpl", Version: "1.0.0",
		TemplateSnapshot: "{}", Status: ReleaseStatusSuccess, CreatedAt: NowMS(), Concurrency: 1}
	runs1 := []ReleaseRun{
		{ID: "run-1-b", ReleaseID: rel1.ID, ServerID: "srv-b", Status: ReleaseStatusSuccess},
		{ID: "run-1-a", ReleaseID: rel1.ID, ServerID: "srv-a", Status: ReleaseStatusSuccess},
	}
	if err := st.CreateRelease(ctx, rel1, runs1); err != nil {
		t.Fatalf("创建发布失败: %v", err)
	}
	hosts, err = st.LatestReleaseServerHosts(ctx, app.ID)
	if err != nil {
		t.Fatalf("查询目标主机失败: %v", err)
	}
	if len(hosts) != 2 || hosts[0] != "10.0.0.2" || hosts[1] != "10.0.0.9" {
		t.Fatalf("应去重并按 host 升序返回，实际 %v", hosts)
	}

	// 更晚的发布只打到 srv-b → 以最近一次发布为准。
	rel2 := &Release{ID: "rel-hosts-2", AppID: app.ID, TemplateID: "tpl", Version: "1.0.1",
		TemplateSnapshot: "{}", Status: ReleaseStatusSuccess, CreatedAt: NowMS() + 1000, Concurrency: 1}
	if err := st.CreateRelease(ctx, rel2, []ReleaseRun{
		{ID: "run-2-b", ReleaseID: rel2.ID, ServerID: "srv-b", Status: ReleaseStatusSuccess},
	}); err != nil {
		t.Fatalf("创建发布失败: %v", err)
	}
	hosts, err = st.LatestReleaseServerHosts(ctx, app.ID)
	if err != nil {
		t.Fatalf("查询目标主机失败: %v", err)
	}
	if len(hosts) != 1 || hosts[0] != "10.0.0.9" {
		t.Fatalf("应只看最近一次发布，实际 %v", hosts)
	}
}
