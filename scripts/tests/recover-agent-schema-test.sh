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
exit "${PGREP_EXIT:-1}"
EOF2
cat > "$T/bin/openclaw" <<'EOF2'
#!/usr/bin/env bash
echo doctor >> "$TEST_ROOT/actions"
printf changed > "$TEST_ROOT/home/claworc/.openclaw/agents/a/agent/openclaw-agent.sqlite"
exit "${DOCTOR_EXIT:-0}"
EOF2
cat > "$TEST_ROOT/command/s6-svc" <<'EOF2'
#!/usr/bin/env bash
echo "svc $1 $2" >> "$TEST_ROOT/actions"
if [ "$1" = -d ] && [ "${BREAK_AFTER_PREFLIGHT:-0}" = 1 ]; then rm -f "$TEST_ROOT$BREAK_MARKER/.complete"; fi
if [ "$1" = -u ] && [ "${READY_ON_START:-0}" = 1 ]; then echo "[gateway] ready" >> "$TEST_ROOT/var/log/claworc/openclaw.log"; fi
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
export READY_ON_START=1
run --force || fail 'successful recovery failed'
grep -q 'gateway ready' "$T/out" || fail 'readiness not detected'
unset READY_ON_START
# Missing logs must not be interpreted as no mismatch.
rm "$TEST_ROOT/var/log/claworc/openclaw.log"
if run; then fail 'missing log accepted'; fi
grep -q 'failed to read gateway log' "$T/out" || fail 'log failure not reported'
echo 'recovery tests passed'
