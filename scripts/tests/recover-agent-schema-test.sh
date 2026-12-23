#!/usr/bin/env bash
set -euo pipefail
SCRIPT=$(cd "$(dirname "$0")/.." && pwd)/recover-agent-schema.sh
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
export TEST_ROOT=$T/root PATH="$T/bin:$PATH"
mkdir -p "$T/bin" "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent" "$TEST_ROOT/run/service/svc-agent" "$TEST_ROOT/var/log/claworc" "$TEST_ROOT/command"
cat > "$T/bin/docker" <<'DOCKER'
#!/usr/bin/env python3
import os,sys,subprocess
args=sys.argv[1:]
assert args.pop(0)=='exec'
while args[0].startswith('-'):
    option=args.pop(0)
    if option in ('-u','-e'): args.pop(0)
args.pop(0) # container
assert args.pop(0)=='bash'
mode=args.pop(0); source=args.pop(0) if mode=='-c' else sys.stdin.read()
r=os.environ['TEST_ROOT']
for p in ('/home/claworc','/run/service','/var/log/claworc','/command'):
    source=source.replace(p,r+p)
# Service selection and backup paths are returned in container namespace.
if mode == '-s' and args and args[0] == '--': args.pop(0)
args=[r+a if a.startswith('/home/claworc/') else a for a in args]
p=subprocess.run(['bash','-c',source,'bash']+args,stdout=subprocess.PIPE)
out=p.stdout.decode().replace(r,'')
sys.stdout.write(out); sys.exit(p.returncode)
DOCKER
cat > "$T/bin/pgrep" <<'EOF2'
#!/usr/bin/env bash
if [ -n "${PGREP_EXIT:-}" ]; then exit "$PGREP_EXIT"; fi
if [ -f "$TEST_ROOT/running" ]; then cat "$TEST_ROOT/pid"; exit 0; fi
exit 1
EOF2
cat > "$T/bin/openclaw" <<'EOF2'
#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then
    [ "${VERSION_FAIL:-0}" = 0 ] || exit 3
    if [ -f "$TEST_ROOT/version-changed" ]; then echo 2.0; else echo 1.0; fi
    exit 0
fi
echo doctor >> "$TEST_ROOT/actions"
[ "${CHANGE_VERSION:-0}" = 0 ] || touch "$TEST_ROOT/version-changed"
printf changed > "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent/openclaw-agent.sqlite"
exit "${DOCTOR_EXIT:-0}"
EOF2
cat > "$TEST_ROOT/command/s6-svc" <<'EOF2'
#!/usr/bin/env bash
echo "svc $1 $2" >> "$TEST_ROOT/actions"
if [ "$1" = -d ] && [ "${BREAK_AFTER_PREFLIGHT:-0}" = 1 ]; then rm -f "$TEST_ROOT$BREAK_MARKER/.complete"; fi
if [ "$1" = -d ]; then rm -f "$TEST_ROOT/running"; fi
if [ "$1" = -u ]; then
    if [ "${REPLACE_ON_ENABLE:-0}" = 1 ]; then echo 222 > "$TEST_ROOT/pid"; fi
    exit 0
fi
if [ "$1" = -o ]; then
    if [[ "$2" = *svc-openclaw ]] && [ "$(cat "$TEST_ROOT/home/claworc/.openclaw/.claworc-doctor-version" 2>/dev/null || :)" != 1.0 ]; then
        openclaw doctor --fix --non-interactive
    fi
    echo 111 > "$TEST_ROOT/pid"
    [ "${HEALTHY_ON_START:-1}" = 0 ] || touch "$TEST_ROOT/running"
    if [ "${READY_ON_START:-0}" = 1 ]; then echo "[gateway] ready" >> "$TEST_ROOT/var/log/claworc/openclaw.log"; fi
    if [ "${FAIL_ON_START:-0}" = 1 ]; then echo "Gateway failed to start" >> "$TEST_ROOT/var/log/claworc/openclaw.log"; fi
    if [ "${EXIT_AFTER_READY:-0}" = 1 ]; then rm -f "$TEST_ROOT/running"; fi
fi
EOF2
cat > "$TEST_ROOT/command/s6-svstat" <<'EOF2'
#!/usr/bin/env bash
[ "${SVSTAT_EXIT:-0}" = 0 ] || exit 1
if [ "${SUPERVISED_UP:-1}" = 1 ] && [ -f "$TEST_ROOT/running" ]; then echo "true $(cat "$TEST_ROOT/pid") @123"; else echo "false 0 @123"; fi
EOF2
cat > "$TEST_ROOT/command/s6-svwait" <<'EOF2'
#!/usr/bin/env bash
exit "${WAIT_EXIT:-0}"
EOF2
chmod +x "$T/bin/"* "$TEST_ROOT/command/"*
DB=$TEST_ROOT/home/claworc/.openclaw/agents/a/agent/openclaw-agent.sqlite
printf original > "$DB"
printf 'SqliteSchemaMismatchError\n' > "$TEST_ROOT/var/log/claworc/openclaw.log"
run() { bash "$SCRIPT" test "$@" >"$T/out" 2>&1; }
fail() { cat "$T/out"; echo "FAIL: $*" >&2; exit 1; }
# Failure despite unchanged schema must never restore or restart.
export DOCTOR_EXIT=7
if run; then fail 'doctor failure returned success'; fi
grep -q 'doctor failed (exit 7)' "$T/out" || fail 'doctor exit not reported'
[ "$(cat "$DB")" = changed ] || fail 'doctor changes were rolled back'
! grep -q 'svc -u' "$TEST_ROOT/actions" || fail 'restarted after doctor failure'
backup=$(sed -n 's/.*backup complete at //p' "$T/out")
[ -n "$backup" ] || fail 'backup path missing'
# Restore removes sidecars not present at backup time.
printf stale > "$DB-wal"; printf stale > "$DB-shm"
run --restore "$backup" || fail 'restore failed'
[ "$(cat "$DB")" = original ] && [ ! -e "$DB-wal" ] && [ ! -e "$DB-shm" ] || fail 'absent sidecars not restored exactly'
# A second backup includes sidecars, and restore puts their exact contents back.
printf wal > "$DB-wal"; printf shm > "$DB-shm"
if run --force; then fail 'doctor failure returned success'; fi
backup=$(sed -n 's/.*backup complete at //p' "$T/out")
printf other > "$DB-wal"; rm "$DB-shm"
run --restore "$backup" || fail 'restore with sidecars failed'
[ "$(cat "$DB-wal")" = wal ] && [ "$(cat "$DB-shm")" = shm ] || fail 'sidecar contents not restored'
# Invalid restores must fail before any service stop.
assert_no_stop() {
    local count
    count=$(grep -c '^svc -d' "$TEST_ROOT/actions" || :)
    if run --restore "$1"; then fail "invalid restore accepted: $1"; fi
    [ "$(grep -c '^svc -d' "$TEST_ROOT/actions" || :)" = "$count" ] || fail 'invalid restore stopped service'
}
assert_no_stop "$backup/nested"
assert_no_stop /home/claworc/.openclaw/backups/schema-recovery-missing
mv "$TEST_ROOT/home/claworc/.openclaw/backups" "$TEST_ROOT/home/claworc/.openclaw/real-backups"
ln -s real-backups "$TEST_ROOT/home/claworc/.openclaw/backups"
assert_no_stop "$backup"
rm "$TEST_ROOT/home/claworc/.openclaw/backups"; mv "$TEST_ROOT/home/claworc/.openclaw/real-backups" "$TEST_ROOT/home/claworc/.openclaw/backups"
rm "$DB-shm"; ln -s /nonexistent "$DB-shm"; assert_no_stop "$backup"; rm "$DB-shm"
mv "$TEST_ROOT$backup/.complete" "$TEST_ROOT$backup/.pending"
assert_no_stop "$backup"
mv "$TEST_ROOT$backup/.pending" "$TEST_ROOT$backup/.complete"
mv "$TEST_ROOT$backup/a/agent/openclaw-agent.sqlite-wal" "$T/wal"
ln -s "$T/wal" "$TEST_ROOT$backup/a/agent/openclaw-agent.sqlite-wal"
assert_no_stop "$backup"
rm "$TEST_ROOT$backup/a/agent/openclaw-agent.sqlite-wal"
mv "$T/wal" "$TEST_ROOT$backup/a/agent/openclaw-agent.sqlite-wal"
mv "$TEST_ROOT$backup/a" "$TEST_ROOT$backup/real-a"
ln -s real-a "$TEST_ROOT$backup/a"
assert_no_stop "$backup"
rm "$TEST_ROOT$backup/a"; mv "$TEST_ROOT$backup/real-a" "$TEST_ROOT$backup/a"
mv "$TEST_ROOT/home/claworc/.openclaw/agents/a" "$TEST_ROOT/home/claworc/.openclaw/agents/real-a"
ln -s real-a "$TEST_ROOT/home/claworc/.openclaw/agents/a"
assert_no_stop "$backup"
rm "$TEST_ROOT/home/claworc/.openclaw/agents/a"; mv "$TEST_ROOT/home/claworc/.openclaw/agents/real-a" "$TEST_ROOT/home/claworc/.openclaw/agents/a"
# Critical validation repeats after the stop; no files are copied on failure.
printf untouched > "$DB"
export BREAK_AFTER_PREFLIGHT=1 BREAK_MARKER=$backup
if run --restore "$backup"; then fail 'post-stop invalidation accepted'; fi
[ "$(cat "$DB")" = untouched ] || fail 'restore copied after post-stop invalidation'
grep -q 'service left stopped' "$T/out" || fail 'post-stop failure not reported'
unset BREAK_AFTER_PREFLIGHT BREAK_MARKER
touch "$TEST_ROOT$backup/.complete"
# Unsafe backup sources (including dangling symlinks, directories and linked
# intermediate directories) fail without doctor or a completion marker.
assert_bad_source() {
    local doctors markers
    doctors=$(grep -c '^doctor$' "$TEST_ROOT/actions" || :)
    markers=$(find "$TEST_ROOT/home/claworc/.openclaw/backups" -name .complete | wc -l)
    if run --force; then fail 'unsafe backup source accepted'; fi
    [ "$(grep -c '^doctor$' "$TEST_ROOT/actions" || :)" = "$doctors" ] || fail 'doctor ran after invalid source'
    [ "$(find "$TEST_ROOT/home/claworc/.openclaw/backups" -name .complete | wc -l)" = "$markers" ] || fail 'invalid source produced complete backup'
}
rm "$DB-wal"; ln -s /nonexistent "$DB-wal"; assert_bad_source; rm "$DB-wal"
mkdir "$DB-wal"; assert_bad_source; rmdir "$DB-wal"
mv "$DB" "$T/db"; ln -s "$T/db" "$DB"; assert_bad_source; rm "$DB"; mv "$T/db" "$DB"
mv "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent" "$TEST_ROOT/home/claworc/.openclaw/agents/a/real"
ln -s real "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent"; assert_bad_source
rm "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent"; mv "$TEST_ROOT/home/claworc/.openclaw/agents/a/real" "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent"
ln -s /nonexistent "$TEST_ROOT/home/claworc/.openclaw/openclaw.json"; assert_bad_source; rm "$TEST_ROOT/home/claworc/.openclaw/openclaw.json"
# Legacy service selection and ambiguity refusal.
mv "$TEST_ROOT/run/service/svc-agent" "$TEST_ROOT/run/service/svc-openclaw"
if run --force; then fail 'doctor failure returned success'; fi
grep -q 'stopping /run/service/svc-openclaw' "$T/out" || fail 'legacy service not selected'
mkdir "$TEST_ROOT/run/service/svc-agent"
if run --force; then fail 'ambiguous service accepted'; fi
grep -q 'cannot identify agent service' "$T/out" || fail 'ambiguous service not reported'
rmdir "$TEST_ROOT/run/service/svc-agent"
# Errors from process inspection cannot be treated as stopped.
export PGREP_EXIT=2
if run --force; then fail 'failed process check accepted'; fi
grep -q 'cannot verify gateway stopped' "$T/out" || fail 'process check failure not reported'
# A failed stop never invokes doctor.
unset PGREP_EXIT
export WAIT_EXIT=1
before=$(grep -c '^doctor$' "$TEST_ROOT/actions")
if run --force; then fail 'failed stop accepted'; fi
[ "$(grep -c '^doctor$' "$TEST_ROOT/actions")" = "$before" ] || fail 'doctor ran after failed stop'
unset WAIT_EXIT DOCTOR_EXIT
stamp=$TEST_ROOT/home/claworc/.openclaw/.claworc-doctor-version
printf 'old\n' > "$stamp"
export DOCTOR_EXIT=7
if run --force; then fail 'failed doctor accepted'; fi
[ "$(cat "$stamp")" = old ] || fail 'failed doctor stamped version'
unset DOCTOR_EXIT
export VERSION_FAIL=1
before=$(grep -c '^doctor$' "$TEST_ROOT/actions")
if run --force; then fail 'unknown version accepted'; fi
[ "$(cat "$stamp")" = old ] || fail 'unknown version stamped'
[ "$(grep -c '^doctor$' "$TEST_ROOT/actions")" = "$before" ] || fail 'doctor ran with unknown version'
unset VERSION_FAIL
export CHANGE_VERSION=1
if run --force; then fail 'version change accepted'; fi
[ "$(cat "$stamp")" = old ] || fail 'changed version stamped'
unset CHANGE_VERSION
rm "$TEST_ROOT/version-changed"
mv "$stamp" "$T/old-stamp"
mkdir "$stamp"
before=$(grep -c '^svc -u' "$TEST_ROOT/actions" || :)
if run --force; then fail 'stamp write failure accepted'; fi
[ "$(grep -c '^svc -u' "$TEST_ROOT/actions" || :)" = "$before" ] || fail 'started after stamp failure'
rmdir "$stamp"; mv "$T/old-stamp" "$stamp"
export READY_ON_START=1
before=$(grep -c '^doctor$' "$TEST_ROOT/actions")
run --force || fail 'successful recovery failed'
grep -q 'gateway ready' "$T/out" || fail 'readiness not detected'
[ "$(cat "$stamp")" = 1.0 ] || fail 'successful doctor did not stamp version'
[ "$(grep -c '^doctor$' "$TEST_ROOT/actions")" -eq "$((before + 1))" ] || fail 'legacy startup ran doctor a second time'
export EXIT_AFTER_READY=1
if run --force; then fail 'silent exit after ready accepted'; fi
grep -q 'supervised health check failed' "$T/out" || fail 'silent exit not reported'
[ ! -f "$TEST_ROOT/running" ] || fail 'silent exit not stopped'
unset EXIT_AFTER_READY
export REPLACE_ON_ENABLE=1
if run --force; then fail 'replacement after ready accepted'; fi
grep -q 'gateway changed during supervision transition' "$T/out" || fail 'replacement not reported'
[ ! -f "$TEST_ROOT/running" ] || fail 'replacement not stopped'
unset REPLACE_ON_ENABLE
export FAIL_ON_START=1
if run --force; then fail 'ready followed by failure accepted'; fi
grep -q 'gateway failed to start' "$T/out" || fail 'failure not prioritized'
unset FAIL_ON_START
export SUPERVISED_UP=0
if run --force; then fail 'unsupervised readiness accepted'; fi
grep -q 'supervised health check failed' "$T/out" || fail 'supervisor failure not reported'
unset SUPERVISED_UP
export HEALTHY_ON_START=0
if run --force; then fail 'dead gateway readiness accepted'; fi
grep -q 'supervised health check failed' "$T/out" || fail 'dead gateway not reported'
unset HEALTHY_ON_START
export SVSTAT_EXIT=1
if run --force; then fail 'failed supervisor query accepted'; fi
unset SVSTAT_EXIT
# Integrated service does not depend on the legacy stamp or version command.
mv "$TEST_ROOT/run/service/svc-openclaw" "$TEST_ROOT/run/service/svc-agent"
export VERSION_FAIL=1
before=$(grep -c '^svc -o' "$TEST_ROOT/actions" || :)
if run --force; then fail 'integrated manual handoff returned success'; fi
grep -q 'doctor succeeded; integrated wrapper requires manual start' "$T/out" || fail 'integrated handoff not reported'
[ "$(grep -c '^svc -o' "$TEST_ROOT/actions" || :)" = "$before" ] || fail 'integrated wrapper started automatically'
[ ! -f "$TEST_ROOT/running" ] || fail 'integrated service not left stopped'
unset VERSION_FAIL READY_ON_START
# Missing logs must not be interpreted as no mismatch.
rm "$TEST_ROOT/var/log/claworc/openclaw.log"
if run; then fail 'missing log accepted'; fi
grep -q 'failed to read gateway log' "$T/out" || fail 'log failure not reported'
echo 'recovery tests passed'
