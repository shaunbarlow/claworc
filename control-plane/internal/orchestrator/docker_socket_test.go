package orchestrator

import (
	"github.com/docker/docker/api/types/mount"
	"testing"
)

func TestDockerSocketMountOptIn(t *testing.T) {
	if got := dockerSocketMounts(false); len(got) != 0 {
		t.Fatalf("default-off socket mounts = %v", got)
	}
	got := dockerSocketMounts(true)
	if len(got) != 1 || got[0].Type != mount.TypeBind || got[0].Source != "/var/run/docker.sock" || got[0].Target != "/var/run/docker.sock" || got[0].ReadOnly {
		t.Fatalf("unexpected socket mount: %#v", got)
	}
}
