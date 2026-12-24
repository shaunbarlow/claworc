# Docker socket access for an agent

By default, instances do not mount the host Docker socket. An administrator can
opt a specific instance in through its Settings tab when using the Docker
backend. This is intentionally not inherited by cloned instances. The setting
is stored immediately, but the container must be recreated using Restart (or
started after being stopped) for the change to take effect. **Disabling access
does not revoke it from an already running container until recreation succeeds.**

**Security:** this is unrestricted access to the Docker daemon. An agent can
create privileged containers, mount host files, and control other containers;
it can effectively gain host-root control. A read-only socket mount does not
make the Docker API read-only. Only grant it to agents trusted with the host.
Changes made or containers created by an agent are not reversed on revocation.

The Docker backend binds `/var/run/docker.sock` from the Docker daemon host to
the same path in the agent. The host must provide a Docker-compatible socket
at that path; alternative socket paths and remote-daemon configurations need
separate operator setup and are not automatically discovered. Kubernetes is
not supported by this option. Existing shared-folder host mount restrictions
remain in force.

The standard agent images add their `claworc` user to the socket's existing
numeric group at startup without changing the socket's ownership or mode. This
requires updated agent images and typical group-writable socket permissions;
custom images and unusual ACLs or user-namespace remapping may need additional
configuration. Socket access does not install a Docker CLI: use an image with
one or install a compatible client. Docker bind mount source paths are resolved
on the daemon host, not inside the agent, so paths in agent volumes do not
necessarily exist at the same host path. Containers started by the agent are
siblings, not children of the agent container; their resources are not bounded
by the agent's own memory limit and they can persist after the agent stops.
