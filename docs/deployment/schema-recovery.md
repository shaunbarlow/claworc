# Agent schema recovery

`scripts/recover-agent-schema.sh CONTAINER [--force]` is an operator-initiated
recovery for an agent gateway failing with a SQLite schema mismatch. Run it on
the Docker host; `--force` bypasses only log detection. It recognizes exactly
one of the integrated image's `svc-agent` and the legacy `svc-openclaw`. If
both or neither exist it refuses to guess. It stops the selected s6 service,
checks for a gateway process, backs up each agent database and its existing WAL
and SHM files under `/home/claworc/.openclaw/backups/schema-recovery-*`, then
runs doctor. It only automatically starts the legacy service, and only if doctor succeeds. For legacy
`svc-openclaw`, it captures the installed version before doctor and checks it
again afterwards, then atomically updates the startup doctor-version stamp.
This prevents the legacy startup from rerunning doctor for a stale stamp. If
the version cannot be verified or the stamp cannot be written, the service
remains stopped; a failed doctor never updates the stamp. Backups are retained.

For integrated `svc-agent`, successful doctor execution ends with a **nonzero
exit**, the backup path, and an explicit manual-start handoff; the service remains
stopped. The integrated image runs a wrapper around a gateway pipeline, so its
s6 PID and a log line cannot establish the continued identity of the gateway
child. An operator must inspect doctor results, start the service using the
container’s normal operational procedure, and independently verify the live
gateway and readiness. Do not interpret the nonzero exit as a completed
automated recovery.

For legacy `svc-openclaw`, the script starts the service with s6's one-shot mode, so a process that exits
before readiness cannot be silently replaced by s6. It checks new log output
for a startup failure before accepting readiness, requires the gateway itself
(not a wrapper) to be the s6-supervised process, and verifies its s6 PID and
state-change timestamp again after enabling normal restart supervision. Unexpected wrapper-based legacy services fail closed and need manual investigation. A failure
or timeout after start triggers a stop request and waits for confirmation; if
that cannot be confirmed, inspect the service manually. Do not have another
operator or automation alter the service during recovery. The check is
point-in-time, not a network probe or guarantee of continued health; monitor
the service after recovery. Log rotation or unrelated writers to the gateway
log during recovery can cause ambiguous results and must be avoided.
Use a maintenance window and ensure no other process writes the databases:
stopping the gateway alone does not establish that other writers are absent.
Keep all writers and filesystem layout changes quiesced throughout backup or
restore, including between restore preflight and its post-stop recheck. The
checks are not locks and do not protect against concurrent changes.

**No automatic rollback is attempted.** Doctor may partially change databases,
configuration, or other state even if it exits nonzero; SQLite `user_version`
does not prove otherwise. On doctor or backup failure the script leaves the
service stopped. After a start, failure or timeout attempts to stop the service. On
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
