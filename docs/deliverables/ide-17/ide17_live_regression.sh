#!/usr/bin/env bash
# IDE-17 临时回归脚本（测试角色用，非产品代码；跑完即从该临时 worktree 删除，不并入分支）。
# 真后端 + DEV-ONLY devssh：覆盖 6 组场景的接口/编排层；前端三态/轮询由 smoke 套件覆盖。
# 所有账号/口令均为本地内存态伪造占位，不含真实凭据；样本全部脱敏虚构。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

PORT="${PORT:-18993}"
SSH_PORT=0
BASE="http://127.0.0.1:${PORT}"
ADMIN_PASS="$(openssl rand -hex 12)"
USER_PASS="$(openssl rand -hex 12)"

TMP_CANDIDATE="${TMPDIR:-/tmp}"
if printf '%s' "$TMP_CANDIDATE" | LC_ALL=C grep -q '[^ -~]'; then TMP_CANDIDATE=/tmp; fi
DATA_DIR="$(mktemp -d "$TMP_CANDIDATE/leadstack-ide17.XXXXXX")"
DEPLOY_ROOT="$DATA_DIR/apps"
LEAD_PID=""; DEVSSH_PID=""
PASS=0; FAIL=0
EVIDENCE="$ROOT/ide17_evidence.log"
: > "$EVIDENCE"

pass() { printf 'PASS | %s\n' "$1" | tee -a "$EVIDENCE"; PASS=$((PASS + 1)); }
fail() { printf 'FAIL | %s\n' "$1" | tee -a "$EVIDENCE"; FAIL=$((FAIL + 1)); }
ev()   { printf 'EV   | %s\n' "$1" | tee -a "$EVIDENCE"; }
check(){ if [ "$2" = "$3" ]; then pass "$1 (期望=$3 实际=$2)"; else fail "$1 (期望=$3 实际=$2)"; fi; }
step() { printf '\n==== %s ====\n' "$1"; }

cleanup() {
  for p in "$DEVSSH_PID" "$LEAD_PID"; do [ -n "$p" ] && kill "$p" 2>/dev/null; done
  wait 2>/dev/null
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT

api() {
  local method="$1" path="$2" body="${3:-}" token="${4:-}"
  local args=(-sS -X "$method" "${BASE}${path}" -H 'Content-Type: application/json')
  [ -n "$token" ] && args+=(-H "Authorization: Bearer ${token}")
  [ -n "$body" ] && args+=(-d "$body")
  curl "${args[@]}" 2>/dev/null
}
code() {
  local method="$1" path="$2" body="${3:-}" token="${4:-}"
  local args=(-sS -o /dev/null -w '%{http_code}' -X "$method" "${BASE}${path}" -H 'Content-Type: application/json')
  [ -n "$token" ] && args+=(-H "Authorization: Bearer ${token}")
  [ -n "$body" ] && args+=(-d "$body")
  curl "${args[@]}" 2>/dev/null
}
jget() { printf '%s' "$1" | jq -r "$2" 2>/dev/null; }
wait_release() {
  local id="$1" want="$2" max="${3:-90}" i st
  for i in $(seq 1 "$max"); do
    st="$(jget "$(api GET "/api/v1/releases/${id}" "" "$TOKEN")" '.data.release.status')"
    [ "$st" = "$want" ] && { echo "$st"; return 0; }
    case "$st" in failed|success|canceled) echo "$st"; return 1;; esac
    sleep 1
  done
  echo "${st:-timeout}"; return 1
}
make_artifact() {
  local name="$1" dir="$DATA_DIR/pkg-$1"
  mkdir -p "$dir"; echo "ide17-payload-$name" > "$dir/payload.txt"
  tar -czf "$DATA_DIR/$name.tar.gz" -C "$dir" .
}
upload_artifact() { jget "$(curl -sS -X POST "${BASE}/api/v1/artifacts/upload" -H "Authorization: Bearer ${TOKEN}" -F "file=@$1;type=application/gzip")" '.data.id'; }

# ---------------------------------------------------------------- 启动
step "环境：devssh + 真实控制端（集成版 4793c0f）"
ssh-keygen -q -t ed25519 -N '' -f "$DATA_DIR/id" >/dev/null 2>&1
./bin/leadstack-devssh --addr "127.0.0.1:${SSH_PORT}" --user devuser --password devpass \
  --authorized-key-file "$DATA_DIR/id.pub" --port-file "$DATA_DIR/ssh.port" > "$DATA_DIR/devssh.log" 2>&1 &
DEVSSH_PID=$!
SPORT=""
for _ in $(seq 1 40); do SPORT="$(cat "$DATA_DIR/ssh.port" 2>/dev/null | tr -d '[:space:]')"; [ -n "$SPORT" ] && break; sleep 0.25; done
[ -n "$SPORT" ] && pass "devssh 就绪 (port=$SPORT)" || { fail "devssh 未就绪"; exit 1; }

env LEADSTACK_LISTEN="127.0.0.1:${PORT}" \
    LEADSTACK_DATA_DIR="$DATA_DIR/data" \
    LEADSTACK_ADMIN_PASSWORD="$ADMIN_PASS" \
    LEADSTACK_SSH_INTERVAL="30s" \
    LEADSTACK_DEPLOY_ROOT="$DEPLOY_ROOT" \
    LEADSTACK_PUBLIC_URL="$BASE" \
    ./bin/leadstack > "$DATA_DIR/lead.log" 2>&1 &
LEAD_PID=$!
for _ in $(seq 1 80); do [ "$(code GET /healthz)" = "200" ] && break; sleep 0.3; done
[ "$(code GET /healthz)" = "200" ] && pass "控制端就绪" || { fail "控制端未就绪"; tail -20 "$DATA_DIR/lead.log"; exit 1; }

TOKEN="$(jget "$(api POST /api/v1/auth/login "$(jq -n --arg p "$ADMIN_PASS" '{username:"admin",password:$p}')")" '.data.token')"
[ -n "$TOKEN" ] && pass "admin 登录" || { fail "admin 登录失败"; exit 1; }

CRED_ID="$(jget "$(api POST /api/v1/credentials "$(jq -n --arg k "$(cat "$DATA_DIR/id")" '{name:"ide17-key",kind:"key",username:"devuser",private_key:$k}')" "$TOKEN")" '.data.id')"

# 3 台服务器：web-01/web-02 持 web，db-01 持 db（不同 deploy root 由 app slug 区分）
mk_server() { # <name> <tags-json>
  jget "$(api POST /api/v1/servers "$(jq -n --arg n "$1" --argjson p "$SPORT" --arg c "$CRED_ID" --argjson t "$2" \
    '{name:$n,host:"127.0.0.1",port:$p,mode:"ssh",credential_id:$c,tags:$t}')" "$TOKEN")" '.data.id'
}
SRV_WEB1="$(mk_server web-01 '["web","bj"]')"
SRV_WEB2="$(mk_server web-02 '["web"]')"
SRV_DB="$(mk_server db-01 '["db"]')"
ev "服务器: web-01=$SRV_WEB1 web-02=$SRV_WEB2 db-01=$SRV_DB (同一 devssh，仅逻辑区分)"
[ -n "$SRV_WEB1" ] && [ -n "$SRV_WEB2" ] && [ -n "$SRV_DB" ] && pass "3 台服务器创建" || { fail "服务器创建失败"; exit 1; }

# 模板（binary，带 sleep 制造可观测的 running 窗口 + 多行日志）
TPL_ID="$(jget "$(api POST /api/v1/templates "$(jq -n --arg c '#!/bin/sh
set -eu
echo ide17-step-1
sleep 3
echo ide17-step-2
sleep 2
echo ide17-step-3' '{name:"ide17-tpl",kind:"binary",content:$c}')" "$TOKEN")" '.data.id')"
make_artifact r1; ART1="$(upload_artifact "$DATA_DIR/r1.tar.gz")"
[ -n "$TPL_ID" ] && [ -n "$ART1" ] && pass "模板与制品创建" || { fail "模板/制品创建失败"; exit 1; }

mk_app() { # <name> <slug> <tags-json-or-empty>
  local body
  if [ -n "$3" ]; then body="$(jq -n --arg n "$1" --arg s "$2" --argjson t "$3" '{name:$n,slug:$s,deploy_mode:"release",server_tags:$t}')"
  else body="$(jq -n --arg n "$1" --arg s "$2" '{name:$n,slug:$s,deploy_mode:"release"}')"; fi
  jget "$(api POST /api/v1/apps "$body" "$TOKEN")" '.data.id'
}
APP_WEB="$(mk_app '电商-web' 'ide17-web' '["web"]')"
APP_PLAIN="$(mk_app '存量-legacy' 'ide17-legacy' '')"
APP_GHOST="$(mk_app '无命中-gpu' 'ide17-gpu' '["gpu"]')"
ev "应用: web=$APP_WEB legacy=$APP_PLAIN gpu=$APP_GHOST"

mk_release() { # <app> <version> <artifact> <server_ids-json> [token] [strategy] [canary_count]
  local body tk="${5:-$TOKEN}" st="${6:-all}" cc="${7:-0}"
  body="$(jq -n --arg a "$1" --arg t "$TPL_ID" --arg v "$2" --arg art "$3" --argjson s "$4" \
    --arg st "$st" --argjson cc "$cc" \
    '{app_id:$a,template_id:$t,version:$v,artifact_id:$art,server_ids:$s,strategy:$st,canary_count:$cc,hold_seconds:1}')"
  api POST /api/v1/releases "$body" "$tk"
}

# ================================================================ 场景 1 主链路
step "场景1 主链路：绑定 web → 目标过滤 → 提交 → 真执行 running→success → 列表首屏可见"
TAGGED="$(api GET "/api/v1/apps/$APP_WEB" "" "$TOKEN")"
check "AC1 应用绑定 server_tags=[web]" "$(jget "$TAGGED" '.data.server_tags | join(",")')" "web"
LEGACY="$(api GET "/api/v1/apps/$APP_PLAIN" "" "$TOKEN")"
check "存量应用 server_tags=[]（非 null/缺失）" "$(printf '%s' "$LEGACY" | jq -c '.data.server_tags' 2>/dev/null)" "[]"
check "存量应用返回体含 server_tags 字段" "$(printf '%s' "$LEGACY" | jq ' .data | has("server_tags")' 2>/dev/null)" "true"

# 前端候选口径：GET /servers?tag=web 只返回持 web 的
TAGLIST="$(api GET '/api/v1/servers?tag=web' "" "$TOKEN")"
check "AC1 GET /servers?tag=web 命中 2 台" "$(jget "$TAGLIST" '.data | length')" "2"
check "AC1 tag=web 结果只含 web-01/web-02（排序后比较）" "$(jget "$TAGLIST" '[.data[].name] | sort | join(",")')" "web-01,web-02"

# 提交命中目标
# 两台逻辑服务器共用同一 devssh 部署根，strategy=all 会并行抢 current 符号链接（仓库 verify_deploy_rollout.sh:160 已注明）；
# 用 canary 串行两批，规避测试环境假象（真实多机不存在共享路径）。
REL1="$(jget "$(mk_release "$APP_WEB" "1.0.0" "$ART1" "$(jq -nc --arg a "$SRV_WEB1" --arg b "$SRV_WEB2" '[$a,$b]')" "$TOKEN" canary 1)" '.data.release.id')"
[ -n "$REL1" ] && pass "AC1 提交命中目标 → 201 且落库 (id=$REL1)" || fail "AC1 提交命中目标失败"
# 真时间维度：先观察 running，再等终态
ST0="$(jget "$(api GET "/api/v1/releases/$REL1" "" "$TOKEN")" '.data.release.status')"
ev "AC1 提交后即时状态=$ST0（编排器异步推进）"
S1="$(wait_release "$REL1" success 90)"
check "AC1 真实执行推进到 success（devssh 真跑）" "$S1" "success"
RUNS1="$(api GET "/api/v1/releases/$REL1/runs" "" "$TOKEN")"
check "AC1 两台 run 都 success" "$(jget "$RUNS1" '[.data.runs[] | select(.status=="success")] | length')" "2"
if [ "$(jget "$RUNS1" '[.data.runs[] | select(.status=="success")] | length')" != "2" ]; then
  ev "AC1 失败诊断: $(printf '%s' "$RUNS1" | jq -c '[.data.runs[]|{server_id,status,failed_step,error}]' 2>/dev/null)"
fi
# 日志增量：after_seq 无重复、无漏行
LOGS1="$(api GET "/api/v1/releases/$REL1/runs/$SRV_WEB1/logs?after_seq=0" "" "$TOKEN")"
SEQ_MIN="$(jget "$LOGS1" '[.data.logs[].seq] | min')"
SEQ_MAX="$(jget "$LOGS1" '[.data.logs[].seq] | max')"
SEQ_N="$(jget "$LOGS1" '.data.logs | length')"
SEQ_UNIQ="$(jget "$LOGS1" '[.data.logs[].seq] | unique | length')"
ev "AC1 日志 seq 范围=$SEQ_MIN..$SEQ_MAX 行数=$SEQ_N 唯一=$SEQ_UNIQ"
[ "$SEQ_N" = "$SEQ_UNIQ" ] && pass "AC1 日志 seq 无重复行" || fail "AC1 日志 seq 出现重复行"
[ "${SEQ_N:-0}" -ge 2 ] && [ "$SEQ_MAX" -ge "$SEQ_MIN" ] && pass "AC1 日志增量多行可读（无空日志）" || fail "AC1 日志行数异常"
# 无漏行：seq 必须从 SEQ_MIN 连续到 SEQ_MAX，行数恰等于跨度
EXPECTED_SPAN=$((SEQ_MAX - SEQ_MIN + 1))
[ "$SEQ_N" = "$EXPECTED_SPAN" ] && pass "AC5 日志 seq 连续 $SEQ_MIN..$SEQ_MAX（无漏行，行数=$SEQ_N）" || fail "AC5 日志 seq 不连续（行数=$SEQ_N 期望=$EXPECTED_SPAN）"
INCR="$(api GET "/api/v1/releases/$REL1/runs/$SRV_WEB1/logs?after_seq=$SEQ_MAX" "" "$TOKEN")"
check "AC1 after_seq=最大seq 后不再重复返回旧行" "$(jget "$INCR" '.data.logs | length')" "0"
# 列表首屏可见 + 应用名正确
LIST1="$(api GET /api/v1/releases "" "$TOKEN")"
check "AC1 列表第一行即本次发布" "$(jget "$LIST1" '.data[0].id')" "$REL1"
check "AC1 列表应用名正确" "$(jget "$LIST1" '.data[0].app_name')" "电商-web"
check "AC1 列表 app_slug 正确" "$(jget "$LIST1" '.data[0].app_slug')" "ide17-web"

# ================================================================ 场景 2 范围受限
step "场景2 范围受限账号：列表/目标候选项按范围收敛 + 区分无权限/无发布"
# 组 G1 仅含 web-01；组 G2 仅含 db-01（有服务器但无发布命中）；空组 G0
G1="$(jget "$(api POST /api/v1/server-groups '{"name":"ide17-g1","description":"仅web-01"}' "$TOKEN")" '.data.id')"
api PUT "/api/v1/server-groups/$G1/servers" "$(jq -nc --arg a "$SRV_WEB1" '{server_ids:[$a]}')" "$TOKEN" >/dev/null
G2="$(jget "$(api POST /api/v1/server-groups '{"name":"ide17-g2","description":"仅db-01"}' "$TOKEN")" '.data.id')"
api PUT "/api/v1/server-groups/$G2/servers" "$(jq -nc --arg a "$SRV_DB" '{server_ids:[$a]}')" "$TOKEN" >/dev/null
G0="$(jget "$(api POST /api/v1/server-groups '{"name":"ide17-g0","description":"空组"}' "$TOKEN")" '.data.id')"

mk_scoped_user() { # <username> <group>
  local role
  role="$(jget "$(api POST /api/v1/roles "$(jq -nc --arg n "$1" --arg g "$2" \
    '{name:$n,permissions:["deploy.read","server.read"],scope:{mode:"groups",group_ids:[$g],server_ids:[]}}')" "$TOKEN")" '.data.key')"
  api POST /api/v1/users "$(jq -nc --arg u "$1" --arg p "$USER_PASS" --arg r "$role" '{username:$u,password:$p,role:$r}')" "$TOKEN" >/dev/null
  jget "$(api POST /api/v1/auth/login "$(jq -nc --arg u "$1" --arg p "$USER_PASS" '{username:$u,password:$p}')")" '.data.token'
}
TK_G1="$(mk_scoped_user ide17-g1-user "$G1")"
TK_G2="$(mk_scoped_user ide17-g2-user "$G2")"
TK_G0="$(mk_scoped_user ide17-g0-user "$G0")"
ev "受限账号就绪: G1(web-01) G2(db-01) G0(空)"

SCOPED_SRV="$(api GET /api/v1/servers "" "$TK_G1")"
check "AC2 G1 账号目标候选项收敛为 1 台" "$(jget "$SCOPED_SRV" '.data | length')" "1"
check "AC2 G1 账号候选仅 web-01" "$(jget "$SCOPED_SRV" '.data[0].name')" "web-01"
SCOPED_LIST="$(api GET /api/v1/releases "" "$TK_G1")"
check "AC2 G1 账号列表可见该发布（与范围有交集）" "$(jget "$SCOPED_LIST" '.data | length')" "1"
check "AC2 G1 账号列表应用名正确" "$(jget "$SCOPED_LIST" '.data[0].app_name')" "电商-web"
# 区分「无权限」与「没有发布」
EMPTY0="$(api GET /api/v1/releases "" "$TK_G0")"
check "AC2 空范围账号 empty_reason=scope_empty" "$(jget "$EMPTY0" '.empty_reason')" "scope_empty"
check "AC2 空范围账号 data=[]" "$(jget "$EMPTY0" '.data | length')" "0"
EMPTY2="$(api GET /api/v1/releases "" "$TK_G2")"
check "AC2 有范围但无发布 empty_reason=scope_no_match" "$(jget "$EMPTY2" '.empty_reason')" "scope_no_match"
ev "AC2 两种空态可区分: scope_empty / scope_no_match"
# 分页模式空范围
EMPTY0P="$(api GET '/api/v1/releases?limit=5' "" "$TK_G0")"
check "AC2 分页模式空范围带 empty_reason" "$(jget "$EMPTY0P" '.empty_reason')" "scope_empty"
# 归因不滥用：全局 admin 空筛选不带 empty_reason
check "AC2 全局 admin 列表非空且无 empty_reason" "$(jget "$(api GET /api/v1/releases "" "$TOKEN")" '.empty_reason // "none"')" "none"

# ================================================================ 场景 3 未绑定存量应用
step "场景3 未绑定标签存量应用：全量可选，发布行为零回归"
REL3="$(jget "$(mk_release "$APP_PLAIN" "1.0.0" "$ART1" "$(jq -nc --arg a "$SRV_DB" '[$a]')")" '.data.release.id')"
[ -n "$REL3" ] && pass "AC3 未绑定应用提交 db-01（越标签但合法）→ 201" || fail "AC3 未绑定应用提交被拦"
S3="$(wait_release "$REL3" success 90)"
check "AC3 未绑定应用发布真实推进到 success" "$S3" "success"

# ================================================================ 场景 4 标签无命中 / 越界 400
step "场景4 标签无命中：前端禁用（smoke 覆盖）+ 绕过前端 API 越界 400"
BAD="$(api POST /api/v1/releases "$(jq -n --arg a "$APP_WEB" --arg t "$TPL_ID" --arg art "$ART1" --arg s "$SRV_DB" \
  '{app_id:$a,template_id:$t,version:"9.9.9",artifact_id:$art,server_ids:[$s]}')" "$TOKEN")"
check "AC4 绑定 web 的应用提交 db-01 → 400" "$(code POST /api/v1/releases "$(jq -n --arg a "$APP_WEB" --arg t "$TPL_ID" --arg art "$ART1" --arg s "$SRV_DB" '{app_id:$a,template_id:$t,version:"9.9.8",artifact_id:$art,server_ids:[$s]}')" "$TOKEN")" "400"
check "AC4 400 报文点名不匹配服务器" "$(printf '%s' "$BAD" | jq -r '.error.message' | grep -c 'db-01')" "1"
check "AC4 400 写明应用标签 web" "$(printf '%s' "$BAD" | jq -r '.error.message' | grep -c 'web')" "1"
ev "AC4 越界报文: $(printf '%s' "$BAD" | jq -c '.error.message' 2>/dev/null)"
# 越界未落库
check "AC4 越界目标未落库（列表不含 9.9.9/9.9.8）" "$(jget "$(api GET /api/v1/releases "" "$TOKEN")" '[.data[] | select(.version=="9.9.9" or .version=="9.9.8")] | length')" "0"
# 标签无命中的应用（gpu 无人持有）：任意目标都被拒
GH="$(api POST /api/v1/releases "$(jq -n --arg a "$APP_GHOST" --arg t "$TPL_ID" --arg art "$ART1" --arg s "$SRV_WEB1" \
  '{app_id:$a,template_id:$t,version:"1.0.0",artifact_id:$art,server_ids:[$s]}')" "$TOKEN")"
check "AC4 无命中标签应用提交任意目标 → 400" "$(code POST /api/v1/releases "$(jq -n --arg a "$APP_GHOST" --arg t "$TPL_ID" --arg art "$ART1" --arg s "$SRV_WEB1" '{app_id:$a,template_id:$t,version:"1.0.1",artifact_id:$art,server_ids:[$s]}')" "$TOKEN")" "400"
ev "AC4 无命中态: $(printf '%s' "$GH" | jq -c '.error.message' 2>/dev/null)"

# ================================================================ 场景 5 实时刷新边界（接口侧证据）
step "场景5 实时刷新边界：终态停（接口侧）+ after_seq 增量（前端 67 项 smoke 覆盖 UI）"
LIST_A="$(api GET "/api/v1/releases/$REL1" "" "$TOKEN")"
sleep 3
LIST_B="$(api GET "/api/v1/releases/$REL1" "" "$TOKEN")"
STA="$(jget "$LIST_A" '.data.release.status')"; STB="$(jget "$LIST_B" '.data.release.status')"
check "AC5 终态后状态不再变化（可安全停表）" "$([ "$STA" = "$STB" ] && echo stable || echo changed)" "stable"
ev "AC5 两次读取状态=$STA/$STB（终态集合 success|failed|canceled）"
LOGS_A="$(api GET "/api/v1/releases/$REL1/runs/$SRV_WEB1/logs?after_seq=0" "" "$TOKEN")"
sleep 2
LOGS_B="$(api GET "/api/v1/releases/$REL1/runs/$SRV_WEB1/logs?after_seq=0" "" "$TOKEN")"
check "AC5 终态后日志不再增长（无重复追加）" "$(jget "$LOGS_A" '.data.logs|length')/$(jget "$LOGS_B" '.data.logs|length')" "$(jget "$LOGS_A" '.data.logs|length')/$(jget "$LOGS_A" '.data.logs|length')"
INCR2="$(api GET "/api/v1/releases/$REL1/runs/$SRV_WEB1/logs?after_seq=2" "" "$TOKEN")"
check "AC5 after_seq=2 返回行 seq 全部 > 2（增量不回放）" "$(jget "$INCR2" '[.data.logs[] | select(.seq<=2)] | length')" "0"

# ================================================================ 场景 6 孤儿数据
step "场景6 孤儿数据：应用已删除的历史发布仍可读"
APP_ORPHAN="$(mk_app '将被删除' 'ide17-orphan' '')"
make_artifact r6; ART6="$(upload_artifact "$DATA_DIR/r6.tar.gz")"
REL6="$(jget "$(mk_release "$APP_ORPHAN" "1.0.0" "$ART6" "$(jq -nc --arg a "$SRV_WEB2" '[$a]')")" '.data.release.id')"
wait_release "$REL6" success 90 >/dev/null
# 运维直删应用（正常 DELETE /apps 有发布时返回 409）→ 制造孤儿发布
sqlite3 "$DATA_DIR/data/leadstack.db" "DELETE FROM apps WHERE id='$APP_ORPHAN';" 2>/dev/null
ORPH_D="$(api GET "/api/v1/releases/$REL6" "" "$TOKEN")"
check "AC6 孤儿发布详情 200" "$(code GET "/api/v1/releases/$REL6" "" "$TOKEN")" "200"
check "AC6 孤儿发布 app_name 为空串" "$(jget "$ORPH_D" '.data.release.app_name')" ""
check "AC6 孤儿详情含 app_name 字段（非缺失）" "$(printf '%s' "$ORPH_D" | jq '.data.release | has("app_name")' 2>/dev/null)" "true"
ORPH_L="$(api GET /api/v1/releases "" "$TOKEN")"
check "AC6 孤儿发布仍在列表可读" "$(jget "$ORPH_L" "[.data[] | select(.id==\"$REL6\")] | length")" "1"
check "AC6 列表孤儿 app_name 为空串且字段存在" "$(jget "$ORPH_L" "[.data[] | select(.id==\"$REL6\")][0] | has(\"app_name\")")" "true"
ev "AC6 孤儿列表行 app_name=$(jget "$ORPH_L" "[.data[] | select(.id==\"$REL6\")][0].app_name // \"(空串)\"")"

# ---------------------------------------------------------------- 汇总
step "汇总"
printf '\nRESULT: PASS=%d FAIL=%d\n' "$PASS" "$FAIL" | tee -a "$EVIDENCE"
[ "$FAIL" -eq 0 ]
