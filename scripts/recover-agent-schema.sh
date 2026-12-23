#!/usr/bin/env bash
# Recover an agent schema, or explicitly restore a backup. See
# docs/deployment/schema-recovery.md for prerequisites and failure handling.
set -euo pipefail

usage() { echo "usage: $0 <container> [--force | --restore <backup-path>]" >&2; exit 2; }
[ $# -ge 1 ] || usage
CONTAINER=$1; shift
MODE=recover
case "${1:-}" in
    '') [ $# -eq 0 ] || usage ;;
    --force) [ $# -eq 1 ] || usage; MODE=force ;;
    --restore) [ $# -eq 2 ] || usage; MODE=restore; BACKUP=$2 ;;
    *) usage ;;
esac
S6=/command
LOG=/var/log/claworc/openclaw.log
OC_HOME=/home/claworc
READY_TIMEOUT=${READY_TIMEOUT:-300}
[[ $READY_TIMEOUT =~ ^[0-9]+$ ]] || usage
log() { printf '[%s] %s\n' "$(date -u +%H:%M:%S)" "$*"; }
cx() { docker exec "$CONTAINER" bash -c "$1"; }
cx_oc() { docker exec -u claworc -e HOME="$OC_HOME" -e OPENCLAW_SERVICE_REPAIR_POLICY=external "$CONTAINER" bash -c "$1"; }

# Refuse ambiguous layouts instead of guessing which service to stop.
SVC=$(cx 'set -e; n=0; for s in /run/service/svc-agent /run/service/svc-openclaw; do
    if [ -d "$s" ]; then n=$((n+1)); found=$s; fi
  done
  [ "$n" -eq 1 ] || { echo "expected exactly one agent service, found $n" >&2; exit 1; }
  echo "$found"') || { log "cannot identify agent service"; exit 1; }
case "$SVC" in /run/service/svc-agent|/run/service/svc-openclaw) ;; *) log "invalid service result"; exit 1;; esac

if [ "$MODE" = recover ]; then
    # Encode match/no-match in output; a failed exec is never a clean miss.
    detection=$(cx "text=\$(tail -n 2000 '$LOG') || exit 2; grep -E 'SqliteSchemaMismatchError|uses schema version' >/dev/null <<<\"\$text\"; rc=\$?; case \$rc in 0) echo match;; 1) echo no-match;; *) exit \$rc;; esac") || { log "failed to read gateway log"; exit 1; }
    case "$detection" in
        match) ;;
        no-match) log "no schema mismatch in recent log; nothing to do (use --force to override)"; exit 0 ;;
        *) log "ambiguous log detection"; exit 1 ;;
    esac
fi

# Validate before stopping, then validate again after the stop. This is not a
# lock: operators must quiesce all writers and filesystem layout changes.
if [ "$MODE" = restore ]; then
    case "$BACKUP" in "$OC_HOME"/.openclaw/backups/schema-recovery-*) ;; *) log "invalid backup path"; exit 1;; esac
    leaf=${BACKUP#"$OC_HOME"/.openclaw/backups/}
    case "$leaf" in */*|*..*) log "invalid backup path"; exit 1;; esac
    read -r -d '' RESTORE_SCRIPT <<'RESTORE' || :
set -euo pipefail
backup=$1; action=$2
root=/home/claworc/.openclaw
# Check every component, not only the final directory. Never follow links.
for dir in /home /home/claworc "$root" "$root/backups" "$backup" "$root/agents"; do
    [ -d "$dir" ] && [ ! -L "$dir" ] || { echo "unsafe directory: $dir" >&2; exit 1; }
done
[ -f "$backup/.complete" ] && [ ! -L "$backup/.complete" ] || exit 1
shopt -s nullglob dotglob
for entry in "$backup"/*; do
    case ${entry##*/} in .complete) continue;; openclaw.json) [ -f "$entry" ] && [ ! -L "$entry" ] || exit 1; continue;; esac
    [ -d "$entry" ] && [ ! -L "$entry" ] && [ -d "$entry/agent" ] && [ ! -L "$entry/agent" ] || exit 1
    [ -f "$entry/agent/openclaw-agent.sqlite" ] && [ ! -L "$entry/agent/openclaw-agent.sqlite" ] || exit 1
done
files=("$backup"/*/agent/openclaw-agent.sqlite)
((${#files[@]})) || exit 1
for src in "${files[@]}"; do
    rel=${src#"$backup"/}; agent=${rel%%/*}; dest=$root/agents/$rel
    for dir in "$backup/$agent" "$backup/$agent/agent" "$root/agents/$agent" "$root/agents/$agent/agent"; do
        [ -d "$dir" ] && [ ! -L "$dir" ] || { echo "unsafe directory: $dir" >&2; exit 1; }
    done
    for file in "$src" "$dest"; do
        [ -f "$file" ] && [ ! -L "$file" ] || { echo "unsafe database: $file" >&2; exit 1; }
        for suffix in -wal -shm; do
            side=$file$suffix
            if [ -e "$side" ] || [ -L "$side" ]; then
                [ -f "$side" ] && [ ! -L "$side" ] || { echo "unsafe sidecar: $side" >&2; exit 1; }
            fi
        done
    done
done
[ "$action" = apply ] || exit 0
for src in "${files[@]}"; do
    rel=${src#"$backup"/}; dest=$root/agents/$rel
    cp -a -- "$src" "$dest"
    for suffix in -wal -shm; do
        if [ -e "$src$suffix" ]; then cp -a -- "$src$suffix" "$dest$suffix"
        else rm -f -- "$dest$suffix"; fi
    done
done
RESTORE
    docker exec -u claworc "$CONTAINER" bash -s -- "$BACKUP" check <<<"$RESTORE_SCRIPT" || { log "restore preflight failed; service not stopped"; exit 1; }
fi

log "stopping $SVC"
cx "$S6/s6-svc -d '$SVC' && $S6/s6-svwait -D -t 60000 '$SVC'" || { log "stop not confirmed; inspect service manually"; exit 1; }
# Encode the process check result so docker failure cannot masquerade as no match.
process_state=$(cx "pgrep -u claworc -f 'openclaw-gateway|openclaw gateway run' >/dev/null; rc=\$?; case \$rc in 0) echo alive;; 1) echo stopped;; *) exit \$rc;; esac") || { log "cannot verify gateway stopped; service left stopped"; exit 1; }
[ "$process_state" = stopped ] || { log "gateway still alive or process state ambiguous; service left stopped"; exit 1; }

if [ "$MODE" = restore ]; then
    log "restoring from $BACKUP; service will remain stopped"
    docker exec -u claworc "$CONTAINER" bash -s -- "$BACKUP" apply <<<"$RESTORE_SCRIPT" || { log "restore validation or copy failed; service left stopped"; exit 1; }
    log "restore complete; service remains stopped. Verify all state before starting it manually."
    exit 0
fi

# A unique directory and completion marker prevent using partial backups.
BACKUP=$(cx_oc 'set -euo pipefail
root=/home/claworc/.openclaw
for dir in /home /home/claworc "$root" "$root/agents"; do
    [ -d "$dir" ] && [ ! -L "$dir" ] || { echo "unsafe directory: $dir" >&2; exit 1; }
done
if [ -e "$root/backups" ] || [ -L "$root/backups" ]; then
    [ -d "$root/backups" ] && [ ! -L "$root/backups" ] || exit 1
else mkdir "$root/backups"; fi
backup=$(mktemp -d "$root/backups/schema-recovery-XXXXXXXX")
shopt -s nullglob dotglob
for entry in "$root"/agents/*; do
    [ -d "$entry" ] && [ ! -L "$entry" ] || exit 1
    if [ -e "$entry/agent" ] || [ -L "$entry/agent" ]; then
        [ -d "$entry/agent" ] && [ ! -L "$entry/agent" ] || exit 1
    fi
done
files=("$root"/agents/*/agent/openclaw-agent.sqlite)
((${#files[@]})) || { echo "no agent databases found" >&2; exit 1; }
# Preflight the whole source set before copying. A dangling symlink is present.
for f in "${files[@]}"; do
    rel=${f#"$root"/agents/}; agent=${rel%%/*}
    for dir in "$root/agents/$agent" "$root/agents/$agent/agent"; do
        [ -d "$dir" ] && [ ! -L "$dir" ] || exit 1
    done
    [ -f "$f" ] && [ ! -L "$f" ] || exit 1
    for suffix in -wal -shm; do
        side=$f$suffix
        if [ -e "$side" ] || [ -L "$side" ]; then [ -f "$side" ] && [ ! -L "$side" ] || exit 1; fi
    done
done
config=$root/openclaw.json
if [ -e "$config" ] || [ -L "$config" ]; then [ -f "$config" ] && [ ! -L "$config" ] || exit 1; fi
for f in "${files[@]}"; do
    rel=${f#"$root"/agents/}; mkdir -p "$backup/${rel%/*}"
    cp -a -- "$f" "$backup/$rel"
    for suffix in -wal -shm; do
        if [ -e "$f$suffix" ] || [ -L "$f$suffix" ]; then cp -a -- "$f$suffix" "$backup/$rel$suffix"; fi
    done
done
if [ -e "$config" ] || [ -L "$config" ]; then cp -a -- "$config" "$backup/"; fi
# Verify copied objects and source presence before certifying completion.
for f in "${files[@]}"; do
    rel=${f#"$root"/agents/}
    for suffix in "" -wal -shm; do
        src=$f$suffix; dst=$backup/$rel$suffix
        if [ -e "$src" ] || [ -L "$src" ]; then
            [ -f "$src" ] && [ ! -L "$src" ] && [ -f "$dst" ] && [ ! -L "$dst" ] || exit 1
        else [ -n "$suffix" ] && [ ! -e "$dst" ] && [ ! -L "$dst" ] || exit 1; fi
    done
done
if [ -e "$config" ] || [ -L "$config" ]; then
    [ -f "$config" ] && [ ! -L "$config" ] && [ -f "$backup/openclaw.json" ] && [ ! -L "$backup/openclaw.json" ] || exit 1
fi
touch "$backup/.complete"
printf "%s\n" "$backup"') || { log "backup failed; service left stopped; inspect partial backup"; exit 1; }
log "backup complete at $BACKUP"

# Legacy startup runs doctor again when its version stamp is stale. Capture the
# same version before doctor and verify it again before stamping; never certify
# an unknown or changed version.
if [ "$SVC" = /run/service/svc-openclaw ]; then
    VERSION=$(cx_oc 'set -o pipefail; openclaw --version | head -1') || { log "cannot determine OpenClaw version; service left stopped, backup at $BACKUP"; exit 1; }
    [ -n "$VERSION" ] && [[ $VERSION != *$'\n'* ]] || { log "invalid OpenClaw version; service left stopped, backup at $BACKUP"; exit 1; }
fi

# Capture the actual doctor exit status, without a filtering pipeline.
log "running openclaw doctor --fix --non-interactive"
if cx_oc 'openclaw doctor --fix --non-interactive'; then :
else
    rc=$?
    log "doctor failed (exit $rc); no rollback or restart attempted; service left stopped, backup at $BACKUP"
    exit 1
fi

if [ "$SVC" = /run/service/svc-openclaw ]; then
    # Pass version as an argument, not shell source. Atomic rename avoids a
    # truncated stamp on write failure; the service is still stopped.
    docker exec -u claworc -e HOME="$OC_HOME" -e OPENCLAW_SERVICE_REPAIR_POLICY=external "$CONTAINER" bash -s -- "$VERSION" <<'STAMP' || { log "version verification or stamp failed; service left stopped, backup at $BACKUP"; exit 1; }
set -euo pipefail
version=$(openclaw --version | head -1)
[ -n "$version" ] && [ "$version" = "$1" ]
stamp=/home/claworc/.openclaw/.claworc-doctor-version
tmp=$(mktemp "${stamp}.XXXXXX")
trap 'rm -f -- "$tmp"' EXIT
printf '%s\n' "$version" > "$tmp"
mv -fT -- "$tmp" "$stamp"
STAMP
fi

# The integrated svc-agent supervises a shell pipeline, not the gateway PID.
# A log line plus wrapper liveness cannot prove that the emitting child is
# still alive. Leave it stopped and require an operator to start and verify it.
if [ "$SVC" = /run/service/svc-agent ]; then
    log "doctor succeeded; integrated wrapper requires manual start and readiness verification; service remains stopped, backup at $BACKUP"
    exit 1
fi

MARK=$(cx "wc -l < '$LOG'") || { log "cannot read log; service left stopped, backup at $BACKUP"; exit 1; }
[[ $MARK =~ ^[[:space:]]*[0-9]+[[:space:]]*$ ]] || { log "invalid log position; service left stopped, backup at $BACKUP"; exit 1; }
# One-shot startup forbids s6 from replacing a failed process before we read
# its ready line. Other operators must not change service state concurrently.
log "starting $SVC once; waiting up to ${READY_TIMEOUT}s for [gateway] ready"
stop_after_start_failure() {
    cx "$S6/s6-svc -d '$SVC' && $S6/s6-svwait -D -t 60000 '$SVC'" || log "could not confirm service stopped; inspect manually"
}
cx "$S6/s6-svc -o '$SVC'" || { log "start failed; backup at $BACKUP"; stop_after_start_failure; exit 1; }
deadline=$((SECONDS + READY_TIMEOUT))
while [ "$SECONDS" -lt "$deadline" ]; do
    new=$(cx "tail -n +$((MARK + 1)) '$LOG'") || { log "cannot read gateway log; backup at $BACKUP"; stop_after_start_failure; exit 1; }
    if grep -q 'Gateway failed to start' <<<"$new"; then log "gateway failed to start; backup at $BACKUP"; stop_after_start_failure; exit 1; fi
    if grep -q '\[gateway\] ready' <<<"$new"; then
        # Require the gateway itself to be the supervised process, not merely
        # an unrelated matching process or a wrapper that can replace children.
        # updownsince also detects rapid PID reuse across supervisor restarts.
        health_cmd="state=\$($S6/s6-svstat -o up,pid,updownsince '$SVC') || exit 1; set -- \$state; [ \$# -eq 3 ] && [ \$1 = true ] || exit 1; case \$2 in ''|*[!0-9]*) exit 1;; esac; pgrep -u claworc -f 'openclaw-gateway|openclaw gateway run' | grep -Fx -- \"\$2\" >/dev/null || exit 1; printf '%s\\n' \"\$state\""
        identity=$(cx "$health_cmd") || { log "gateway readiness observed but supervised health check failed; backup at $BACKUP"; stop_after_start_failure; exit 1; }
        # Re-enable normal s6 restart policy only after the one-shot process is
        # ready. Reject any exit/replacement during the transition.
        cx "$S6/s6-svc -u '$SVC'" || { log "cannot enable normal supervision; backup at $BACKUP"; stop_after_start_failure; exit 1; }
        after=$(cx "$health_cmd") || { log "gateway changed during supervision transition; backup at $BACKUP"; stop_after_start_failure; exit 1; }
        [ "$identity" = "$after" ] || { log "gateway changed during supervision transition; backup at $BACKUP"; stop_after_start_failure; exit 1; }
        log "gateway ready and supervised process healthy; backup at $BACKUP"; exit 0
    fi
    sleep 5
done
log "timed out waiting for gateway; backup at $BACKUP"
stop_after_start_failure
exit 1
