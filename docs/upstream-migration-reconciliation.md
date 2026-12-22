# Upstream migration reconciliation

The fork and upstream independently assigned goose versions 12–15. Goose tracks
numbers, not source names, so retaining both registries is invalid and simply
replacing the fork files would silently skip upstream work on existing fork
installations. Preserve fork migrations 1–23 unchanged.

For integration, omit upstream migration files 12–15 from the merged registry:

- Fork 24 incorporates upstream 12's `llm_gateway_keys` → `llm_proxy_keys`
  data move. It creates the destination if necessary, does not copy IDs, accepts
  already-identical rows, and stops on conflicting rows rather than discarding
  credentials. The conflict must be resolved by an operator before retrying.
- Fork 25 incorporates upstream 13's agent type backfill. It adds the upstream
  column when absent and fills only NULL or empty values with `openclaw`.
- Upstream 14 and 15 are no-op drift markers; their additive schema changes must
  still be integrated through the upstream models and `AutoMigrateAll` list.

The migrations are self-contained because this branch does not yet include
upstream's proxy-key or agent-type models. After merging upstream application
changes, retain 24/25 and check that upstream `LLMProxyKey`, `Instance`, and
all new models in `AutoMigrateAll` are present. Resolve any subsequent upstream
migration version collisions by assigning new fork versions and preserving their
schema/data effects, not by rewriting historical version files. Review any
future upstream data migrations separately.

Test fresh installs, an existing fork database with versions 1–23 recorded,
and an upstream database with versions 12–15 recorded. Include databases with
legacy keys, matching preexisting destination rows, conflicting destination
rows, and preexisting non-OpenClaw agent types. Verify the goose registry has
unique versions and run the database and migration tests. SQLite is covered by
the included tests; validate PostgreSQL and MySQL in their real environments
before production rollout. In particular, MySQL DDL may implicitly commit,
so back up first and do not assume schema changes roll back on error. Both
migrations intentionally reject downgrade; restore a backup for rollback.
