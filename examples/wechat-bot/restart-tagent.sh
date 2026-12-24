#!/bin/bash
# restart-tagent.sh — tagent testator/executer script (遗嘱执行人)
#
# Invoked DETACHED from the agent's own process tree:
#   setsid nohup bash restart-tagent.sh <old_pid> >> logs/restart.log 2>&1 &
# 调用纪律（2026-09-16 远端裁决，假活第三案例）：凡经由 bot 发起的换装/作业调用，
# 必须整体重定向并脱离 bot 管道——`bash restart-tagent.sh <pid> </dev/null >file 2>&1 &`
# 后续 echo 一律写 file 而非 bot stdout；否则 SIGTERM 旧 bot 后调用方会话因写死管道
# 永久阻塞 → probe 恒真 → 回收无墙（af4aa4c7 挂 8h40m 实证）。
# The agent dies mid-way; this script must survive and leave evidence for the
# reincarnated agent to verify (销假). Every outcome lands in restart.log.
#
# Phases (1-2 run while old process still serves => build failure costs nothing):
#   0. preflight: old pid alive & holds the HTTP face port
#   1. env snapshot from /proc/<pid>/environ (exact env inheritance)
#   2. build new binary to /tmp (system Go 1.24, tagent needs >=1.24)
#   3. atomic binary swap (mv; old kept as wechat-bot.prev)
#   4. SIGTERM old (15s grace) -> SIGKILL fallback
#   4b. stage REINCARNATION_NOTICE (scene block for the next process)
#   5. relaunch with snapshot env (python execve), session detached
#   6. healthz loop 90x2s -> OK/FAIL verdict in restart.log
set -u
BASE=/home/lighthouse/tagent/examples/wechat-bot
OLD_PID="${1:?usage: restart-tagent.sh <old_pid>}"
LOGF="$BASE/logs/wechat-bot-default.log"
PIDF="$BASE/logs/.pid-default"
SNAP=/tmp/tagent_env.snapshot
NEWBIN=/tmp/wechat-bot.new
DONEDIR="$BASE/run"
DONEF="$DONEDIR/restart.done"
# 外部探针端口由部署方按需通过 TAGENT_HTTP_PORT 注入；未配置时仅做进程存活校验。
PORT="${TAGENT_HTTP_PORT:-}"
mkdir -p "$DONEDIR" 2>/dev/null
log(){ echo "[$(date '+%F %T')] $*"; }

# 5.8 system-alert dead-man switch: any non-success exit (including SIGTERM
# killing this script mid-flight) stages run/SYSTEM_ALERT so the next bot
# boot injects the failure instead of staying blind (13x FAIL 11:51-12:04).
ALERTF="$DONEDIR/SYSTEM_ALERT"; S58_OK=0; S58_LAST=""
on_exit58(){ rc=$?; [ "$rc" = 0 ] && return 0; [ "$S58_OK" = 1 ] && return 0;
  printf 'restart-tagent.sh FAILED exit=%s at %s\nlast_step: %s\n' "$rc" "$(date '+%F %T')" "${S58_LAST:-n/a}" > "$ALERTF.part" 2>/dev/null && mv -f "$ALERTF.part" "$ALERTF" 2>/dev/null || true; }
trap on_exit58 EXIT TERM INT
log(){ echo "[$(date '+%F %T')] $*"; S58_LAST="$*"; }

# 0-pre. mutual exclusion vs the cron insurance (restart-maintenance.sh is
# wrapped in flock -n on this same lock path by crontab).
exec 9>/tmp/tagent_maintenance.lock
flock -n 9 || { log "FATAL: another restart/insurance holds the lock - abort (no interference)"; exit 1; }

# idempotence gate (crond fires every minute until we succeed/remove marker)
if [ -f /tmp/tagent_restart.done ]; then log "marker present, skip (already restarted)"; exit 0; fi
log "=== restart session start (target pid=$OLD_PID, shell $$) ==="

# >>> health-probe-block（五态探测 R6/D12；tests/gates/test_health_probe_states.sh 逐字提取本区间断言）
# 类别枚举：healthy(200) / auth_fail(401|403) / timeout(curl 28) / unavailable(拒连 curl 7 及其他)
# 分支语义：healthy→继续；auth_fail→AUTH_FAIL 告警并中止判定（**不 kill、不重建、不回滚**）；
#          unavailable|timeout→等待窗口内视为正常状态（进程可能仍在初始化）。
HEALTH_URL="http://127.0.0.1:$PORT/healthz"
PROBE_WAIT_TRIES="${PROBE_WAIT_TRIES:-3}"
PROBE_WAIT_INTERVAL="${PROBE_WAIT_INTERVAL:-2}"
PROBE_MAX_TIME="${PROBE_MAX_TIME:-3}"
PROBE_CODE=""
PROBE_CLASS=""
RL_TOKEN="${TAGENT_HEALTH_TOKEN:-}"
AUTH_ARGS=()
[ -n "$RL_TOKEN" ] && AUTH_ARGS=(-H "Authorization: Bearer $RL_TOKEN")
probe_classify(){ # $1=http_code $2=curl 退出码 → stdout 类别
    case "$2" in
        0)  case "$1" in
                200)     echo healthy ;;
                401|403) echo auth_fail ;;
                *)       echo unavailable ;;
            esac ;;
        28) echo timeout ;;
        *)  echo unavailable ;;
    esac
}
probe_healthz(){ # 打一次探针：置 PROBE_CODE/PROBE_CLASS；返回 curl 退出码
    local rc
    PROBE_CODE=$(curl -s -o "${PROBE_OUT:-/dev/null}" -w '%{http_code}' \
        ${AUTH_ARGS[@]+"${AUTH_ARGS[@]}"} -m "$PROBE_MAX_TIME" "$HEALTH_URL" 2>/dev/null)
    rc=$?
    PROBE_CLASS=$(probe_classify "$PROBE_CODE" "$rc")
    return "$rc"
}
probe_guard(){ # 前置守卫：0=继续（healthy 或等待窗口走完）；3=AUTH_FAIL，调用方须立即 exit 3
    local i
    for i in $(seq 1 "$PROBE_WAIT_TRIES"); do
        probe_healthz
        if [ "$PROBE_CLASS" = "auth_fail" ]; then
            log "AUTH_FAIL: healthz returned $PROBE_CODE — token missing/mismatch (TAGENT_HEALTH_TOKEN). NOT killing; manual fix required"
            return 3
        fi
        if [ "$PROBE_CLASS" = "healthy" ]; then return 0; fi
        log "probe: $PROBE_CLASS (http=$PROBE_CODE) — waiting window $i/$PROBE_WAIT_TRIES"
        if [ "$i" -lt "$PROBE_WAIT_TRIES" ]; then sleep "$PROBE_WAIT_INTERVAL"; fi
    done
    log "probe: waiting window elapsed, still $PROBE_CLASS (http=$PROBE_CODE) — treat as unavailable"
    return 0
}
# <<< health-probe-block

# 0. preflight
kill -0 "$OLD_PID" 2>/dev/null || { log "FATAL: pid $OLD_PID not alive, abort"; exit 1; }
if [ -n "$PORT" ]; then
    ss -tlnp 2>/dev/null | grep -q ":$PORT .*pid=$OLD_PID," || { log "FATAL: pid $OLD_PID does not hold :$PORT, abort"; exit 1; }
    log "preflight ok: pid alive and holds :$PORT"
    probe_guard; PROBE_RC=$?
    if [ "$PROBE_RC" = 3 ]; then
        log "=== restart session end (AUTH_FAIL) ==="
        exit 3
    fi
    log "preflight probe: proceed (class=$PROBE_CLASS http=$PROBE_CODE)"
else
    log "preflight ok: pid $OLD_PID alive (no external health port configured)"
fi

# 1. env snapshot (contains secrets -> chmod 600, removed after success)
tr '\0' '\n' < "/proc/$OLD_PID/environ" > "$SNAP" || { log "FATAL: env snapshot failed"; exit 1; }
chmod 600 "$SNAP"
export GOMEMLIMIT="${GOMEMLIMIT:-1800MiB}"  # heap 软顶：防运行时水位爬上 2G+（2026-09-30 审计后加）
OLD_TRAJ_BYTES="$(stat -c %s data/trajectories/wechat-session.jsonl 2>/dev/null || echo 0)"
log "env snapshot: $(wc -l < "$SNAP") vars"

# 2. build (old service stays up meanwhile)
cd "$BASE" || exit 1
export GOROOT="$(grep '^GOROOT=' "$SNAP" | head -1 | cut -d= -f2-)"
export GOPATH="$(grep '^GOPATH=' "$SNAP" | head -1 | cut -d= -f2-)"
export PATH="$GOROOT/bin:$PATH"
if ! go build -o "$NEWBIN" . ; then
    log "FAIL: build error - old binary untouched, service continues on old process. ABORT (no downtime)."
    exit 1
fi
log "build ok: $(stat -c%s "$NEWBIN") bytes -> $NEWBIN"

# 3. swap (running old process unaffected by mv; backup kept)
cp -p "$BASE/wechat-bot" "$BASE/wechat-bot.prev" || { log "FATAL: backup failed"; exit 1; }
mv -f "$NEWBIN" "$BASE/wechat-bot" || { log "FATAL: swap failed"; exit 1; }
chmod +x "$BASE/wechat-bot"
log "binary swapped (prev kept as wechat-bot.prev)"

# 4. graceful stop
log "sending SIGTERM to $OLD_PID"
kill -TERM "$OLD_PID" 2>/dev/null
for i in $(seq 1 15); do
    kill -0 "$OLD_PID" 2>/dev/null || { log "old process exited after ${i}s"; break; }
    sleep 1
done
if kill -0 "$OLD_PID" 2>/dev/null; then
    log "grace timeout, SIGKILL $OLD_PID"
    kill -KILL "$OLD_PID" 2>/dev/null
    sleep 1
fi
kill -0 "$OLD_PID" 2>/dev/null && { log "FATAL: old process refuses to die"; exit 1; }
log "old process down"

# 4a. trajectory generation archive — MUST run in the handover window (old
#     process confirmed down, new one not yet spawned). E-P2-6: the previous
#     placement after healthz-OK raced the new process's O_APPEND writes —
#     head -c could split a JSON line and the cat-over-truncate could silently
#     overwrite records the new generation had already written, corrupting RL
#     training data with no signal. Single-writer here is structural, not lucky.
TRAJ="data/trajectories/wechat-session.jsonl"
if [ -f "$TRAJ" ]; then
    TRAJ_DIR="$(dirname "$TRAJ")/archive"; mkdir -p "$TRAJ_DIR"
    PRE_BYTES="$OLD_TRAJ_BYTES"
    CUR_BYTES="$(stat -c %s "$TRAJ" 2>/dev/null || echo 0)"
    if [ "${PRE_BYTES:-0}" -gt 0 ] && [ "$PRE_BYTES" -le "$CUR_BYTES" ]; then
        SPLIT_F="$TRAJ_DIR/wechat-session-$(date +%Y%m%d_%H%M%S).jsonl"
        head -c "$PRE_BYTES" "$TRAJ" > "$SPLIT_F"
        SPLIT_SZ="$(stat -c %s "$SPLIT_F" 2>/dev/null || echo 0)"
        if [ "$SPLIT_SZ" = "$PRE_BYTES" ]; then
            gzip -f "$SPLIT_F" && log "trajectory archived: $(basename "$SPLIT_F").gz ($PRE_BYTES bytes)"
            tail -c +"$((PRE_BYTES + 1))" "$TRAJ" > "$TRAJ.tmp" && cat "$TRAJ.tmp" > "$TRAJ" && rm -f "$TRAJ.tmp"
        else
            rm -f "$SPLIT_F"; log "trajectory archive byte-mismatch ($SPLIT_SZ != $PRE_BYTES) - skip rotation"
        fi
    else
        log "trajectory: no pre-restart offset (PRE=${PRE_BYTES:-0}), skip rotation"
    fi
    ls -1t "$TRAJ_DIR"/wechat-session-*.jsonl.gz 2>/dev/null | tail -n +6 | xargs -r rm -f
fi

# 4b. reincarnation notice (staged pre-spawn: next process reads it on boot).
#     Gap fixed 2026-09-11: manual hot-swap produced no scene block — the
#     reincarnated agent booted blind and the old agent had to hand-stage one.
if cat > "$DONEDIR/REINCARNATION_NOTICE" <<EOF
reincarnated_at: $(date +%F\ %T)
old_pid: $OLD_PID
new_pid: pending
reason: manual-hotswap
build_sha: $(sha256sum "$BASE/wechat-bot" | cut -c1-12)
binary_size: $(stat -c%s "$BASE/wechat-bot")
log_pointer: $BASE/logs/restart.log
note: staged by restart-tagent.sh before spawn; consumed (renamed) by the new process on boot
EOF
then log "reincarnation notice staged (pre-spawn): $DONEDIR/REINCARNATION_NOTICE"
else log "WARN: notice staging failed (non-blocking)"
fi

# 5. relaunch with exact env (python execve re-injection), detached session
cd "$BASE" || exit 1
setsid nohup python3 -c "
import os
env = dict(l.split('=',1) for l in open('$SNAP', encoding='utf-8', errors='surrogateescape').read().splitlines() if '=' in l)
os.chdir('$BASE')
os.execve('./wechat-bot', ['./wechat-bot'], env)
" >> "$LOGF" 2>&1 9>&- &
NEW_PID=$!
echo "$NEW_PID" > "$PIDF"
log "launched pid=$NEW_PID (env re-injected)"

# 6. health check loop
# 分类与分支统一走 health-probe-block（与前置探测同一套判定）；未配置外部探针端口时以进程存活为准。
PROBE_OUT=/tmp/tagent_healthz.json
for i in $(seq 1 90); do
    sleep 2
    if [ -z "$PORT" ]; then
        if kill -0 "$NEW_PID" 2>/dev/null; then
            echo "$NEW_PID" > "$DONEF"
            touch /tmp/tagent_restart.done; log "RESTART OK: pid=$NEW_PID alive after ~$((i*2))s"
            if [ "$SNAP" != "$DONEDIR/env.snapshot" ]; then
                cp -f "$SNAP" "$DONEDIR/env.snapshot" 2>/dev/null && chmod 600 "$DONEDIR/env.snapshot"
            fi
            rm -f "$SNAP"
            S58_OK=1
            log "=== restart session end (SUCCESS) ==="
            exit 0
        fi
        touch /tmp/tagent_restart.failed; log "FAIL: new process $NEW_PID died during startup - see tail of $LOGF; rollback hint: cp wechat-bot.prev wechat-bot && restart"
        log "=== restart session end (FAILED) ==="
        exit 1
    fi
    probe_healthz
    if [ "$PROBE_CLASS" = "auth_fail" ]; then
        log "AUTH_FAIL: healthz returned $PROBE_CODE — token missing/mismatch (TAGENT_HEALTH_TOKEN). NOT killing; manual fix required"
        rm -f /tmp/tagent_restart.done
        log "=== restart session end (AUTH_FAIL) ==="
        exit 3
    fi
    if [ "$PROBE_CLASS" = "healthy" ]; then
        LISTEN_PID=$(ss -tlnp 2>/dev/null | grep ":$PORT " | grep -oE 'pid=[0-9]+' | head -1 | cut -d= -f2)
        # 2026-09-12 00:23 lesson: healthz OK alone is a false positive - in the
        # script race the "RESTART OK" line credited a pid that was not the
        # spawned one. Require the face-port listener to be our spawn (setsid keeps
        # the pid; if it forked, accept only when the spawn pid itself is gone).
        if [ -n "$LISTEN_PID" ] && [ "$LISTEN_PID" != "$NEW_PID" ] && kill -0 "$NEW_PID" 2>/dev/null; then
            log "note: healthz up but listener pid=$LISTEN_PID != spawned $NEW_PID - keep waiting"
            continue
        fi
        echo "${LISTEN_PID:-$NEW_PID}" > "$DONEF"  # handshake: insurance baseline = real listening pid
        touch /tmp/tagent_restart.done; log "RESTART OK: healthz=$(cat /tmp/tagent_healthz.json) new_pid=${LISTEN_PID:-?} after ~$((i*2))s"
        # archive env snapshot for the next reincarnation (same fallback as insurance v2)
        if [ "$SNAP" != "$DONEDIR/env.snapshot" ]; then
            cp -f "$SNAP" "$DONEDIR/env.snapshot" 2>/dev/null && chmod 600 "$DONEDIR/env.snapshot"
        fi
        rm -f "$SNAP"
        S58_OK=1
log "=== restart session end (SUCCESS) ==="
        exit 0
    fi
    if ! kill -0 "$NEW_PID" 2>/dev/null; then
        touch /tmp/tagent_restart.failed; log "FAIL: new process $NEW_PID died during startup - see tail of $LOGF; rollback hint: cp wechat-bot.prev wechat-bot && restart"
        log "=== restart session end (FAILED) ==="
        exit 1
    fi
done
rm -f /tmp/tagent_restart.done; touch /tmp/tagent_restart.timeout
log "FAIL: healthz not up in 180s (process may still be initializing) - manual check required"
log "=== restart session end (TIMEOUT) ==="
exit 1
