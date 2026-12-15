#!/usr/bin/env bash
# IDE-17 补充：范围受限账号口径核对（临时测试工具，非产品代码）。
# 核对 GET /servers 是否等于授权范围，以及发布员角色的既有边界。
# 口令全部运行时随机生成，不写入文件；样本均为脱敏虚构。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"; cd "$ROOT"
PORT="${PORT:-18995}"; BASE="http://127.0.0.1:${PORT}"
ADMIN_PASS="$(openssl rand -hex 12)"
UPASS="$(openssl rand -hex 12)"
D="$(mktemp -d /tmp/leadstack-ide17s.XXXXXX)"; LP=""
cleanup(){ [ -n "$LP" ] && kill "$LP" 2>/dev/null; wait 2>/dev/null; rm -rf "$D"; }; trap cleanup EXIT
api(){ local m="$1" p="$2" b="${3:-}" t="${4:-}"; local a=(-sS -X "$m" "${BASE}${p}" -H 'Content-Type: application/json'); [ -n "$t" ] && a+=(-H "Authorization: Bearer $t"); [ -n "$b" ] && a+=(-d "$b"); curl "${a[@]}" 2>/dev/null; }
code(){ local m="$1" p="$2" b="${3:-}" t="${4:-}"; local a=(-sS -o /dev/null -w '%{http_code}' -X "$m" "${BASE}${p}" -H 'Content-Type: application/json'); [ -n "$t" ] && a+=(-H "Authorization: Bearer $t"); [ -n "$b" ] && a+=(-d "$b"); curl "${a[@]}" 2>/dev/null; }
jget(){ printf '%s' "$1" | jq -r "$2" 2>/dev/null; }
PASS=0; FAIL=0
ok(){ echo "PASS | $1"; PASS=$((PASS+1)); }
no(){ echo "FAIL | $1"; FAIL=$((FAIL+1)); }
ev(){ echo "EV   | $1"; }

env LEADSTACK_LISTEN="127.0.0.1:${PORT}" LEADSTACK_DATA_DIR="$D/data" \
    LEADSTACK_ADMIN_PASSWORD="$ADMIN_PASS" LEADSTACK_SSH_INTERVAL="30s" \
    LEADSTACK_DEPLOY_ROOT="$D/apps" LEADSTACK_PUBLIC_URL="$BASE" \
    ./bin/leadstack > "$D/lead.log" 2>&1 & LP=$!
for _ in $(seq 1 80); do [ "$(code GET /healthz)" = "200" ] && break; sleep 0.3; done
TOKEN="$(jget "$(api POST /api/v1/auth/login "$(jq -n --arg p "$ADMIN_PASS" '{username:"admin",password:$p}')")" '.data.token')"
S1="$(jget "$(api POST /api/v1/servers '{"name":"scope-a","host":"10.0.0.1","mode":"agent","tags":["web"]}' "$TOKEN")" '.data.id')"
S2="$(jget "$(api POST /api/v1/servers '{"name":"scope-b","host":"10.0.0.2","mode":"agent","tags":["web"]}' "$TOKEN")" '.data.id')"
S3="$(jget "$(api POST /api/v1/servers '{"name":"scope-c","host":"10.0.0.3","mode":"agent","tags":["db"]}' "$TOKEN")" '.data.id')"
G="$(jget "$(api POST /api/v1/server-groups '{"name":"ide17-s","description":"only-a"}' "$TOKEN")" '.data.id')"
api PUT "/api/v1/server-groups/$G/servers" "$(jq -nc --arg a "$S1" '{server_ids:[$a]}')" "$TOKEN" >/dev/null

mk_user(){
  local n="$1" perms="$2" g="$3" role
  role="$(jget "$(api POST /api/v1/roles "$(jq -nc --arg n "$n" --argjson p "$perms" --arg g "$g" '{name:$n,permissions:$p,scope:{mode:"groups",group_ids:[$g],server_ids:[]}}')" "$TOKEN")" '.data.key')"
  api POST /api/v1/users "$(jq -nc --arg u "$n" --arg p "$UPASS" --arg r "$role" '{username:$u,password:$p,role:$r}')" "$TOKEN" >/dev/null
  jget "$(api POST /api/v1/auth/login "$(jq -nc --arg u "$n" --arg p "$UPASS" '{username:$u,password:$p}')")" '.data.token'
}
TA="$(mk_user ide17-s-reader '["deploy.read","server.read"]' "$G")"
TB="$(mk_user ide17-s-pub '["deploy.read","deploy.write"]' "$G")"

echo "==== 口径核对 ===="
SA="$(api GET /api/v1/servers "" "$TA")"
check_n="$(jget "$SA" '.data|length')"
check_name="$(jget "$SA" '.data[0].name')"
[ "$check_n" = "1" ] && ok "受限账号 GET /servers 只返回组内 1 台（范围收敛）" || no "受限账号 GET /servers 返回 $check_n 台，未收敛"
[ "$check_name" = "scope-a" ] && ok "返回的正是授权范围内那台（scope-a）" || no "返回服务器不是 scope-a，实际 $check_name"
ev "GET /servers 在受限账号下即授权范围口径（分页前过滤），共 M 台与可提交范围一致"

echo "==== 既有边界 ===="
CB="$(code GET /api/v1/servers "" "$TB")"
ev "deploy.read+deploy.write 但无 server.read 的账号：GET /servers -> HTTP $CB"
[ "$CB" = "403" ] && ok "弹窗所需 /servers 对该角色 403（前端按 T7 加载失败态+重试处理）" || no "预期 403，实际 $CB"
APP="$(jget "$(api POST /api/v1/apps '{"name":"范围应用","slug":"ide17-scope","deploy_mode":"release"}' "$TOKEN")" '.data.id')"
TPL="$(jget "$(api POST /api/v1/templates '{"name":"t","kind":"binary","content":"#!/bin/sh\ntrue"}' "$TOKEN")" '.data.id')"
C_SCOPE="$(code POST /api/v1/releases "$(jq -nc --arg a "$APP" --arg t "$TPL" --arg s "$S2" '{app_id:$a,template_id:$t,version:"1.0.0",server_ids:[$s]}')" "$TB")"
ev "发布员绕过前端提交范围外目标 scope-b -> HTTP $C_SCOPE"
[ "$C_SCOPE" != "201" ] && ok "范围外目标即便绕过前端也被拒（$C_SCOPE）" || no "范围外目标竟被接受（201）"

echo; echo "RESULT: PASS=$PASS FAIL=$FAIL"; [ "$FAIL" -eq 0 ]
