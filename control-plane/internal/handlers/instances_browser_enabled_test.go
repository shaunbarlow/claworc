package handlers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gluk-w/claworc/control-plane/internal/database"
)

// nonLegacyInstance creates a running instance on the on-demand browser
// layout. createTestInstance leaves ContainerImage empty, which
// IsLegacyEmbedded treats as legacy, so on-demand tests must set a real agent image.
func nonLegacyInstance(t *testing.T, name, display string) database.Instance {
	t.Helper()
	inst := createTestInstance(t, name, display)
	if err := database.DB.Model(&inst).Update("container_image", "claworc/openclaw:latest").Error; err != nil {
		t.Fatalf("set container image: %v", err)
	}
	inst.ContainerImage = "claworc/openclaw:latest"
	return inst
}

// buildJSONRequest is buildRequest plus a JSON body.
func buildJSONRequest(t *testing.T, method, url string, user *database.User, chiParams map[string]string, body string) *http.Request {
	t.Helper()
	req := buildRequest(t, method, url, user, chiParams)
	req.Body = io.NopCloser(bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// stubBridge satisfies the handlers.BrowserBridge interface so BrowserStatus
// takes the non-nil-bridge path; none of its methods should be reached by
// these tests.
type stubBridge struct{}

func (stubBridge) EnsureSession(context.Context, uint, uint) error { return nil }
func (stubBridge) DialCDP(context.Context, uint) (io.ReadWriteCloser, error) {
	return nil, fmt.Errorf("stub")
}
func (stubBridge) DialVNC(context.Context, uint) (io.ReadWriteCloser, error) {
	return nil, fmt.Errorf("stub")
}
func (stubBridge) VNCDialer(context.Context, uint) (func(context.Context, string, string) (net.Conn, error), error) {
	return nil, fmt.Errorf("stub")
}
func (stubBridge) TestConnection(context.Context, uint) (string, error) { return "", nil }
func (stubBridge) Reconnect(context.Context, uint) error                { return nil }
func (stubBridge) Touch(uint)                                           {}

// A false migration marker must not disable an on-demand browser.
func TestBrowserStatus_IgnoresMigrationMarker(t *testing.T) {
	setupTestDB(t)
	// setupTestDB migrates only the core tables; the enabled/"stopped" branch
	// of BrowserStatus queries browser_sessions.
	if err := database.DB.AutoMigrate(&database.BrowserSession{}); err != nil {
		t.Fatalf("migrate browser_sessions: %v", err)
	}
	prev := BrowserBridgeRef
	BrowserBridgeRef = stubBridge{}
	t.Cleanup(func() { BrowserBridgeRef = prev })

	inst := nonLegacyInstance(t, "bot-ben4", "Ben4")
	user := createTestUser(t, "admin")
	req := func() *http.Request {
		return buildRequest(t, "GET", "/api/v1/instances/{id}/browser/status", user,
			map[string]string{"id": fmt.Sprintf("%d", inst.ID)})
	}

	// Enabled (default): no session row → "stopped".
	w := httptest.NewRecorder()
	BrowserStatus(w, req())
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if got := parseResponse(t, w)["state"]; got != "stopped" {
		t.Errorf("state = %v, want stopped", got)
	}

	// A false marker still yields "stopped".
	if err := database.DB.Model(&inst).Update("browser_enabled", false).Error; err != nil {
		t.Fatalf("disable: %v", err)
	}
	w = httptest.NewRecorder()
	BrowserStatus(w, req())
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if got := parseResponse(t, w)["state"]; got != "stopped" {
		t.Errorf("state = %v, want stopped", got)
	}
}

// recordingBridge proves requests reach provisioning with an old false marker.
type recordingBridge struct {
	stubBridge
	calls              int
	instanceID, userID uint
}

func (b *recordingBridge) EnsureSession(_ context.Context, instanceID, userID uint) error {
	b.calls++
	b.instanceID, b.userID = instanceID, userID
	return nil
}

func TestBrowserOnDemand_IgnoresMigrationMarker(t *testing.T) {
	setupTestDB(t)
	if err := database.DB.AutoMigrate(&database.BrowserSession{}); err != nil {
		t.Fatal(err)
	}
	inst := nonLegacyInstance(t, "bot-ben5", "Ben5")
	if err := database.DB.Model(&inst).Update("browser_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	user := createTestUser(t, "admin")
	bridge := &recordingBridge{}
	prev := BrowserBridgeRef
	BrowserBridgeRef = bridge
	t.Cleanup(func() { BrowserBridgeRef = prev })
	params := map[string]string{"id": fmt.Sprint(inst.ID), "*": "websockify"}
	w := httptest.NewRecorder()
	BrowserStart(w, buildRequest(t, http.MethodPost, "/api/v1/instances/{id}/browser/start", user, params))
	if w.Code != http.StatusOK {
		t.Fatalf("start: status %d body=%s", w.Code, w.Body.String())
	}
	if got := parseResponse(t, w)["state"]; got != "stopped" {
		t.Fatalf("start state = %v", got)
	}
	if bridge.calls != 1 || bridge.instanceID != inst.ID || bridge.userID != user.ID {
		t.Fatalf("start provisioning: calls=%d instance=%d user=%d", bridge.calls, bridge.instanceID, bridge.userID)
	}
	w = httptest.NewRecorder()
	DesktopProxy(w, buildRequest(t, http.MethodGet, "/api/v1/instances/{id}/desktop/websockify", user, params))
	// The stub dialer deliberately fails after provisioning.
	if w.Code != http.StatusBadGateway || bridge.calls != 2 {
		t.Fatalf("desktop: status %d calls=%d body=%s", w.Code, bridge.calls, w.Body.String())
	}
}

// Cloning an old false marker produces an on-demand clone with the default marker.
func TestCloneInstance_OldBrowserMarkerDefaultsToOnDemand(t *testing.T) {
	cloneSetup(t)

	src := nonLegacyInstance(t, "bot-ben6", "Ben6")
	if err := database.DB.Model(&src).Update("browser_enabled", false).Error; err != nil {
		t.Fatalf("seed src: %v", err)
	}
	user := createTestUser(t, "admin")

	w := httptest.NewRecorder()
	CloneInstance(w, reqClone(t, src.ID, user))
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	dstID := uint(parseResponse(t, w)["id"].(float64))

	var dst database.Instance
	if err := database.DB.First(&dst, dstID).Error; err != nil {
		t.Fatalf("load dst: %v", err)
	}
	if !dst.BrowserEnabled {
		t.Errorf("BrowserEnabled = false on clone, want true")
	}
}
