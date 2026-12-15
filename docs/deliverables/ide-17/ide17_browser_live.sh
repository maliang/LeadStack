#!/usr/bin/env bash
# IDE-17 真机时间维度（临时测试工具，非产品代码）：真实控制端 + devssh + 真实浏览器。
# 造一条 running 发布 → 浏览器停在列表页不点刷新 → 观察状态自动推进到 成功 → 终态停轮询。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
PORT="${PORT:-18994}"
BASE="http://127.0.0.1:${PORT}"
ADMIN_PASS="$(openssl rand -hex 12)"
VERSION="live-9.7.0"
TMP_CANDIDATE="${TMPDIR:-/tmp}"
if printf '%s' "$TMP_CANDIDATE" | LC_ALL=C grep -q '[^ -~]'; then TMP_CANDIDATE=/tmp; fi
DATA_DIR="$(mktemp -d "$TMP_CANDIDATE/leadstack-ide17b.XXXXXX")"
LEAD_PID=""; DEVSSH_PID=""
cleanup(){ for p in "$DEVSSH_PID" "$LEAD_PID"; do [ -n "$p" ] && kill "$p" 2>/dev/null; done; wait 2>/dev/null; rm -rf "$DATA_DIR"; }
trap cleanup EXIT
api(){ local m="$1" p="$2" b="${3:-}" t="${4:-}"; local a=(-sS -X "$m" "${BASE}${p}" -H 'Content-Type: application/json'); [ -n "$t" ] && a+=(-H "Authorization: Bearer $t"); [ -n "$b" ] && a+=(-d "$b"); curl "${a[@]}" 2>/dev/null; }
jget(){ printf '%s' "$1" | jq -r "$2" 2>/dev/null; }

ssh-keygen -q -t ed25519 -N '' -f "$DATA_DIR/id" >/dev/null 2>&1
./bin/leadstack-devssh --addr "127.0.0.1:0" --user devuser --password devpass \
  --authorized-key-file "$DATA_DIR/id.pub" --port-file "$DATA_DIR/ssh.port" > "$DATA_DIR/devssh.log" 2>&1 &
DEVSSH_PID=$!
SPORT=""; for _ in $(seq 1 40); do SPORT="$(cat "$DATA_DIR/ssh.port" 2>/dev/null | tr -d '[:space:]')"; [ -n "$SPORT" ] && break; sleep 0.25; done
[ -n "$SPORT" ] || { echo "FAIL | devssh 未就绪"; exit 1; }
env LEADSTACK_LISTEN="127.0.0.1:${PORT}" LEADSTACK_DATA_DIR="$DATA_DIR/data" \
    LEADSTACK_ADMIN_PASSWORD="$ADMIN_PASS" LEADSTACK_SSH_INTERVAL="30s" \
    LEADSTACK_DEPLOY_ROOT="$DATA_DIR/apps" LEADSTACK_PUBLIC_URL="$BASE" \
    ./bin/leadstack > "$DATA_DIR/lead.log" 2>&1 &
LEAD_PID=$!
for _ in $(seq 1 80); do [ "$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/healthz")" = "200" ] && break; sleep 0.3; done
TOKEN="$(jget "$(api POST /api/v1/auth/login "$(jq -n --arg p "$ADMIN_PASS" '{username:"admin",password:$p}')")" '.data.token')"
[ -n "$TOKEN" ] || { echo "FAIL | 登录失败"; exit 1; }

CRED="$(jget "$(api POST /api/v1/credentials "$(jq -n --arg k "$(cat "$DATA_DIR/id")" '{name:"k",kind:"key",username:"devuser",private_key:$k}')" "$TOKEN")" '.data.id')"
SRV="$(jget "$(api POST /api/v1/servers "$(jq -n --argjson p "$SPORT" --arg c "$CRED" '{name:"live-web",host:"127.0.0.1",port:$p,mode:"ssh",credential_id:$c,tags:["web"]}')" "$TOKEN")" '.data.id')"
APP="$(jget "$(api POST /api/v1/apps '{"name":"实时联调应用","slug":"ide17-live","deploy_mode":"release","server_tags":["web"]}' "$TOKEN")" '.data.id')"
# 模板含 sleep 制造足够长的 running 窗口，便于浏览器观察「不点刷新自动推进」
TPL="$(jget "$(api POST /api/v1/templates "$(jq -n --arg c '#!/bin/sh
set -eu
echo live-step-1
sleep 8
echo live-step-2' '{name:"live-tpl",kind:"binary",content:$c}')" "$TOKEN")" '.data.id')"
mkdir -p "$DATA_DIR/pkg"; echo live > "$DATA_DIR/pkg/p.txt"; tar -czf "$DATA_DIR/a.tar.gz" -C "$DATA_DIR/pkg" .
ART="$(jget "$(curl -sS -X POST "${BASE}/api/v1/artifacts/upload" -H "Authorization: Bearer $TOKEN" -F "file=@$DATA_DIR/a.tar.gz;type=application/gzip")" '.data.id')"
REL="$(jget "$(api POST /api/v1/releases "$(jq -n --arg a "$APP" --arg t "$TPL" --arg v "$VERSION" --arg art "$ART" --arg s "$SRV" '{app_id:$a,template_id:$t,version:$v,artifact_id:$art,server_ids:[$s]}')" "$TOKEN")" '.data.release.id')"
[ -n "$REL" ] || { echo "FAIL | 创建发布失败"; exit 1; }
echo "EV   | 真实后端已创建 running 发布 id=$REL version=$VERSION"

LEADSTACK_PORT="$PORT" LEADSTACK_ADMIN_PASS="$ADMIN_PASS" LIVE_VERSION="$VERSION" LIVE_RELEASE_ID="$REL" \
  node scripts/ide17_browser_live.mjs
exit $?
