package api

import (
	"context"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

func TestBuildPlanScriptRendersPlaceholders(t *testing.T) {
	app := &store.App{
		ID: "app", Slug: "demo", DeployMode: store.DeployModeScript,
		Root:           strPtrOrNil("/www/wwwroot/demo"),
		DeployScript:   strPtrOrNil("cd {{ROOT}}\n./deploy.sh {{VERSION}} {{RELEASE_ID}}\n"),
		RollbackScript: strPtrOrNil("cd {{ROOT}}\n./rollback.sh {{PREV_RELEASE_ID}}\n"),
	}
	release := &store.Release{ID: "rel-1", Version: "20261208-1"}
	plan, err := (&deployOrchestrator{}).buildPlanFor(context.Background(), derefStr(app.DeployScript), store.TemplateKindBinary,
		nil, release, app, "/www/wwwroot/demo", "rel-prev", func(string, string) {})
	if err != nil {
		t.Fatalf("构建脚本计划失败: %v", err)
	}
	var script string
	for _, step := range plan.Steps {
		if step.Name == "write-deploy-script" {
			script = step.Command
		}
	}
	if strings.Contains(script, "{{") || !strings.Contains(script, "/www/wwwroot/demo") {
		t.Fatalf("脚本占位符未渲染: %s", script)
	}
	if strings.Contains(script, "{{VERSION}}") || !strings.Contains(script, "20261208-1") {
		t.Fatalf("版本占位符未渲染: %s", script)
	}
}
