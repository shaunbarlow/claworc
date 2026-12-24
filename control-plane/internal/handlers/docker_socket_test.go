package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gluk-w/claworc/control-plane/internal/database"
	"github.com/gluk-w/claworc/control-plane/internal/orchestrator"
)

type socketTestOrchestrator struct {
	*mockOrchestrator
	backend string
}

func (o *socketTestOrchestrator) BackendName() string { return o.backend }
func (o *socketTestOrchestrator) GetInstanceStatus(context.Context, string) (string, error) {
	return "stopped", nil
}

func TestDockerSocketInstanceOptIn(t *testing.T) {
	setupTestDB(t)
	old := orchestrator.Get()
	t.Cleanup(func() { orchestrator.Set(old) })
	orch := &socketTestOrchestrator{mockOrchestrator: &mockOrchestrator{}, backend: "docker"}
	orchestrator.Set(orch)
	inst := createTestInstance(t, "bot-socket", "Socket")
	admin := createTestUser(t, "admin")
	id := fmt.Sprint(inst.ID)
	request := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		UpdateInstance(w, buildJSONRequest(t, http.MethodPut, "/instances/"+id, admin, map[string]string{"id": id}, body))
		return w
	}
	if inst.DockerSocketEnabled || buildCreateParams(inst).DockerSocketEnabled {
		t.Fatal("new instance must default to off")
	}
	w := request(`{"docker_socket_enabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body.String())
	}
	if err := database.DB.First(&inst, inst.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !inst.DockerSocketEnabled || !buildCreateParams(inst).DockerSocketEnabled {
		t.Fatal("enabled setting not propagated")
	}
	response := parseResponse(t, w)
	if response["docker_socket_enabled"] != true || response["requires_restart"] != true {
		t.Fatal("response did not report enabled and require recreation")
	}
	w = request(`{}`)
	if w.Code != http.StatusOK {
		t.Fatalf("omitted: %d %s", w.Code, w.Body.String())
	}
	if err := database.DB.First(&inst, inst.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !inst.DockerSocketEnabled {
		t.Fatal("omitted setting changed")
	}
	w = request(`{"docker_socket_enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body.String())
	}
	if err := database.DB.First(&inst, inst.ID).Error; err != nil {
		t.Fatal(err)
	}
	if inst.DockerSocketEnabled || buildCreateParams(inst).DockerSocketEnabled {
		t.Fatal("disable not propagated")
	}
	orch.backend = "kubernetes"
	w = request(`{"docker_socket_enabled":true}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported backend: %d %s", w.Code, w.Body.String())
	}
}

func TestDockerSocketNonAdminForbidden(t *testing.T) {
	setupTestDB(t)
	if err := database.DB.AutoMigrate(&database.Team{}, &database.TeamMember{}); err != nil {
		t.Fatal(err)
	}
	inst := createTestInstance(t, "bot-socket-user", "Socket")
	user := createTestUser(t, "user")
	if err := database.DB.Create(&database.TeamMember{TeamID: inst.TeamID, UserID: user.ID, Role: database.TeamRoleManager}).Error; err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(inst.ID)
	for _, value := range []string{"true", "false"} {
		w := httptest.NewRecorder()
		UpdateInstance(w, buildJSONRequest(t, http.MethodPut, "/instances/"+id, user, map[string]string{"id": id}, `{"docker_socket_enabled":`+value+`}`))
		if w.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s: %d %s", value, w.Code, w.Body.String())
		}
	}
}
