package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gluk-w/claworc/control-plane/internal/database"
)

func TestBrowserGateCompatibilityDoesNotMutateMarker(t *testing.T) {
	setupTestDB(t)
	user := createTestUser(t, "admin")
	for _, legacy := range []bool{false, true} {
		for _, marker := range []bool{false, true} {
			name := fmt.Sprintf("legacy=%t/marker=%t", legacy, marker)
			t.Run(name, func(t *testing.T) {
				inst := createTestInstance(t, fmt.Sprintf("compat-%t-%t", legacy, marker), "Browser gate")
				if !legacy {
					if err := database.DB.Model(&inst).Update("container_image", "claworc/openclaw:latest").Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := database.DB.Model(&inst).Update("browser_enabled", marker).Error; err != nil {
					t.Fatal(err)
				}
				for _, body := range []string{`{"browser_enabled":true}`, `{"browser_enabled":false}`, `{}`, `invalid`} {
					w := httptest.NewRecorder()
					req := buildJSONRequest(t, http.MethodPatch, "/api/v1/instances/{id}/browser-enabled", user, map[string]string{"id": fmt.Sprint(inst.ID)}, body)
					SetBrowserEnabled(w, req)
					if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "no longer supported") {
						t.Fatalf("body %s: got %d: %s", body, w.Code, w.Body.String())
					}
					var row database.Instance
					if err := database.DB.First(&row, inst.ID).Error; err != nil {
						t.Fatal(err)
					}
					if row.BrowserEnabled != marker {
						t.Fatalf("body %s: marker = %t, want %t", body, row.BrowserEnabled, marker)
					}
				}
			})
		}
	}
}

func TestBrowserGateCompatibilityValidatesAccess(t *testing.T) {
	setupTestDB(t)
	user := createTestUser(t, "admin")
	for _, tc := range []struct {
		id   string
		user *database.User
		want int
	}{
		{"bad-id", user, http.StatusBadRequest},
		{"999999", user, http.StatusNotFound},
		{"999999", nil, http.StatusForbidden},
	} {
		w := httptest.NewRecorder()
		SetBrowserEnabled(w, buildJSONRequest(t, http.MethodPatch, "/api/v1/instances/{id}/browser-enabled", tc.user, map[string]string{"id": tc.id}, `{}`))
		if w.Code != tc.want {
			t.Errorf("id %q: got %d, want %d: %s", tc.id, w.Code, tc.want, w.Body.String())
		}
	}
}
