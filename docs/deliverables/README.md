# 过程交付物归档（IDE 系列）

本目录与 `docs/reports/` 下的同名系列文件，是 IDE 系列需求在评审、回归、观测过程中产出的
**过程文档与实测证据**，不是产品代码：不参与 `make build` / `go test` / 前端构建，也不进发布产物。
归档只为可追溯，权威口径仍以 `README.md`、`docs/ARCHITECTURE.md`、`docs/UPGRADE.md` 及产品代码为准。

## 归整口径

- 文档类报告按仓库既有约定放在 `docs/reports/`（`review-drill-ide-22.md` 同类），文件名用小写 kebab-case。
- 脚本、实测证据与数据表放在本目录；`ide-17/` 集中放 IDE-17 的回归/实时脚本与证据。
- 原始位置 `attachments/`、`ide17-deliverables/` 与仓库根目录的 CSV 已收拢，内容完全重复的副本只留一份。

## 内容索引

| 文件 | 来源 | 内容 |
|---|---|---|
| `docs/reports/ide-11-attribution-repro.md` | `attachments/IDE-11-归因复现附录.md` | IDE-11 归因复现手顺与临时 Go 用例源码 |
| `docs/reports/ide-17-regression-repro.md` | `ide17-deliverables/IDE-17-回归复现附录.md` | IDE-17 端到端回归可复现命令、手顺与踩坑记录 |
| `docs/reports/ide-18-ops-manual-snapshot.md` | `attachments/IDE-18-操作手册与发布说明.md` | IDE-18 文档改动评审快照（权威内容在 README.md 与 docs/UPGRADE.md） |
| `docs/reports/ide-26-design.md` | `attachments/ide26-design.md` | IDE-26 界面三态设计稿（只出稿、不改代码） |
| `ide-17/ide17_live_regression.sh` | `ide17-deliverables/` | 6 组场景真实接口/编排层回归脚本 |
| `ide-17/ide17_browser_live.sh`、`ide17_browser_live.mjs` | `ide17-deliverables/` | 真实浏览器 + 真后端的时间维度验证脚本 |
| `ide-17/ide17_scope_edge.sh` | `ide17-deliverables/` | 范围受限账号口径核对脚本 |
| `ide-17/IDE-17-实测证据.txt` | `ide17-deliverables/` | 实测证据汇总（= `ide17_final.log` + `ide17_browser_run3.log` + `ide17_scope_edge.log` 三份日志原样拼接） |
| `review-observability-seed-2026-12-14.csv` | `attachments/` 与仓库根目录两份相同副本 | 审核判定可观测性种子数据（判定元数据，非运行数据） |

## 安全口径

已逐文件核查，不含密钥、token、真实凭据或个人数据：

- 口令由 `openssl rand -hex 12` 运行时生成或用内存态伪造占位；登录 token 只存在脚本变量里；
  SSH 密钥由 `ssh-keygen` 在临时目录现场生成。
- `devuser` / `devpass` 是本地 DEV-ONLY `leadstack-devssh` 的假口令，仅用于 127.0.0.1 回环联调；
  文档里的 `<token>` / `<host>` / `<app-id>` 与 `10.0.0.x` 均为占位符或虚构样本。
- CSV 只有判定结论、耗时、run 状态与备注等元数据。

## 复现提示

`docs/reports/ide-17-regression-repro.md` 里的 `bash scripts/ide17_*.sh` 指原始临时 worktree 的
`scripts/` 目录；归档副本在 `ide-17/`，复现时按附录先建 `4793c0f` 的 detached worktree、构建二进制，
再把脚本拷回该 worktree 的 `scripts/` 执行。附录提到的「三份日志见附件 `IDE-17-实测证据.txt`」
即本目录 `ide-17/IDE-17-实测证据.txt`。
