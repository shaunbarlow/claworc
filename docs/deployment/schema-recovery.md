# Agent schema recovery

`scripts/recover-agent-schema.sh CONTAINER [--force]` is an operator-initiated
recovery for an agent gateway failing with a SQLite schema mismatch. Run it on
the Docker host; `--force` bypasses only log detection. It recognizes exactly
one of the integrated image's `svc-agent` and the legacy `svc-openclaw`. If
both or neither exist it refuses to guess. It stops the selected s6 service,
checks for a gateway process, backs up each agent database and its existing WAL
and SHM files under `/home/claworc/.openclaw/backups/schema-recovery-*`, then
runs doctor and starts the service only if doctor succeeds. For legacy
`svc-openclaw`, it captures the installed version before doctor and checks it
again afterwards, then atomically updates the startup doctor-version stamp.
This prevents the legacy startup from rerunning doctor for a stale stamp. If
the version cannot be verified or the stamp cannot be written, the service
remains stopped; a failed doctor never updates the stamp. Backups are retained.

After starting, the script checks new log output for a startup failure before
accepting a ready message, and verifies that s6 reports the service up and a
gateway process is present. Any observed startup failure takes precedence over
readiness, even if both appear in the same log read. This is a point-in-time
check, not a guarantee of continued health or a network readiness probe; monitor
the service after recovery. A failed health check leaves its state as-is.
Use a maintenance window and ensure no other process writes the databases:
stopping the gateway alone does not establish that other writers are absent.
Keep all writers and filesystem layout changes quiesced throughout backup or
restore, including between restore preflight and its post-stop recheck. The
checks are not locks and do not protect against concurrent changes.

**No automatic rollback is attempted.** Doctor may partially change databases,
configuration, or other state even if it exits nonzero; SQLite `user_version`
does not prove otherwise. On doctor or backup failure the script leaves the
service stopped. After a start, failure or timeout leaves its state as-is. On
any ambiguous Docker, log or process status, inspect the container and service
manually. A database-only restore is not a complete rollback of doctor or an
image upgrade. Preserve current data and investigate before restoring; restore
other state and use a compatible image as required. Backups include a copy of
`openclaw.json` when present, but restore does not apply it automatically.

To explicitly restore the database files from a completed backup, after ensuring
there are no other database writers and deciding that losing changes since the
backup is acceptable:

```
scripts/recover-agent-schema.sh CONTAINER --restore /home/claworc/.openclaw/backups/schema-recovery-XXXXXXXX
```

The script validates the backup and destination before stopping the service,
then checks them again after the stop. Invalid preflight leaves the service
untouched; failures after stopping leave it stopped. Only a direct
`schema-recovery-*` child of the backups directory with a regular `.complete`
marker is accepted; symlinked path components and non-regular database or
sidecar files are rejected. Older backups without that marker are not accepted:
inspect and recover them manually after independently verifying their contents;
do not add a marker merely to bypass validation.

This stops and checks the service again. For each database in the backup it
restores the database and replaces WAL/SHM if captured, or removes the
corresponding live sidecar if absent in the backup. It does not remove databases
created later. Restore can fail partway (for example on disk errors): the
service remains stopped; inspect and retry or recover manually. Verify the
complete system state and start the appropriate s6 service manually only when
safe. Do not treat the completion marker as an integrity check or the backup as
a substitute for a tested, independent backup strategy.
