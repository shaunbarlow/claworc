package openclawnative

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/gluk-w/claworc/control-plane/internal/agentshim"
)

// mockExec records ExecOpenclaw calls.
type mockExec struct {
	mu        sync.Mutex
	calls     [][]string
	responses []mockResponse
}

type mockResponse struct {
	stdout, stderr string
	code           int
	err            error
}

func (m *mockExec) ExecOpenclaw(_ context.Context, args ...string) (string, string, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, args)
	if len(m.responses) >= len(m.calls) {
		r := m.responses[len(m.calls)-1]
		return r.stdout, r.stderr, r.code, r.err
	}
	if len(args) > 1 && args[0] == "config" && args[1] == "get" {
		return "{}", "", 0, nil
	}
	return "", "", 0, nil
}

func TestConfigureLLM_AtomicBatchPreservesMetadata(t *testing.T) {
	exec := &mockExec{responses: []mockResponse{{stdout: `{"anthropic/claude":{"alias":"Helpful","params":{"temperature":0.4}},"old/model":{"alias":"old"}}`}}}
	routing := agentshim.LLMRouting{ProxyURL: "http://proxy", DefaultModel: "anthropic/claude", FallbackModels: []string{"openai/gpt"}, Providers: []agentshim.ProviderRoute{{Key: "anthropic", APIKey: "vk", Models: []agentshim.ModelRef{{ID: "claude", ContextWindow: 1000, MaxTokens: 100}}}}}
	if err := NewWithExec(exec).ConfigureLLM(context.Background(), routing); err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 3 || strings.Join(exec.calls[0], " ") != "config get agents.defaults.models --json" || exec.calls[1][0] != "config" || exec.calls[1][1] != "set" || exec.calls[1][2] != "--batch-json" || exec.calls[1][4] != "--replace" || strings.Join(exec.calls[2], " ") != "gateway stop" {
		t.Fatalf("calls: %v", exec.calls)
	}
	var batch []struct {
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal([]byte(exec.calls[1][3]), &batch); err != nil {
		t.Fatal(err)
	}
	values := map[string]json.RawMessage{}
	for _, op := range batch {
		values[op.Path] = op.Value
	}
	if len(values) != 4 {
		t.Fatalf("batch: %s", exec.calls[1][3])
	}
	var allowed map[string]map[string]any
	if err := json.Unmarshal(values["agents.defaults.models"], &allowed); err != nil {
		t.Fatal(err)
	}
	if len(allowed) != 2 || allowed["anthropic/claude"]["alias"] != "Helpful" || allowed["anthropic/claude"]["params"].(map[string]any)["temperature"] != 0.4 || allowed["openai/gpt"] == nil {
		t.Fatalf("allowlist: %v", allowed)
	}
	var providers map[string]providerCfg
	if err := json.Unmarshal(values["models.providers"], &providers); err != nil {
		t.Fatal(err)
	}
	if providers["anthropic"].Models[0].ContextWindow != 1000 || providers["anthropic"].Models[0].MaxTokens != 100 {
		t.Fatalf("provider metadata: %+v", providers)
	}
	var model map[string]any
	if err := json.Unmarshal(values["agents.defaults.model"], &model); err != nil || model["primary"] != "anthropic/claude" {
		t.Fatalf("model: %v, %v", model, err)
	}
}

func TestConfigureLLM_FailuresDoNotRestart(t *testing.T) {
	routing := agentshim.LLMRouting{DefaultModel: "p/m"}
	tests := []struct {
		name      string
		responses []mockResponse
		calls     int
	}{
		{"read transport", []mockResponse{{err: errors.New("offline")}}, 1},
		{"read failure", []mockResponse{{code: 1, stderr: "permission denied"}}, 1},
		{"invalid metadata", []mockResponse{{stdout: `[]`}}, 1},
		{"batch transport", []mockResponse{{stdout: `{}`}, {err: errors.New("offline")}}, 2},
		{"batch rejection", []mockResponse{{stdout: `{}`}, {code: 1, stderr: "invalid"}}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec := &mockExec{responses: tt.responses}
			if err := NewWithExec(exec).ConfigureLLM(context.Background(), routing); err == nil {
				t.Fatal("expected error")
			}
			if len(exec.calls) != tt.calls {
				t.Fatalf("calls: %v", exec.calls)
			}
		})
	}
}

func TestConfigureLLM_UnsetAllowlist(t *testing.T) {
	exec := &mockExec{responses: []mockResponse{{code: 1, stdout: `{"ok":false,"error":{"message":"Config path is valid but unset: agents.defaults.models. The runtime default applies"}}`}}}
	if err := NewWithExec(exec).ConfigureLLM(context.Background(), agentshim.LLMRouting{DefaultModel: "p/m"}); err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 3 {
		t.Fatalf("calls: %v", exec.calls)
	}
}

func TestBuildProvidersJSON(t *testing.T) {
	routing := agentshim.LLMRouting{
		ProxyURL: "http://127.0.0.1:40001",
		Providers: []agentshim.ProviderRoute{
			{Key: "anthropic", APIKey: "vk-abc", APIType: "anthropic-messages",
				Models: []agentshim.ModelRef{{ID: "claude-sonnet-4-5"}}},
			{Key: "custom", APIKey: "vk-def"}, // no api type → default; no models → []
		},
	}
	out, err := BuildProvidersJSON(routing)
	if err != nil {
		t.Fatalf("BuildProvidersJSON: %v", err)
	}
	var providers map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &providers); err != nil {
		t.Fatalf("output not JSON: %v", err)
	}

	anth := providers["anthropic"]
	if anth["baseUrl"] != "http://127.0.0.1:40001" {
		t.Errorf("baseUrl = %v", anth["baseUrl"])
	}
	if anth["api"] != "anthropic-messages" {
		t.Errorf("api = %v", anth["api"])
	}
	if anth["apiKey"] != "vk-abc" {
		t.Errorf("apiKey = %v", anth["apiKey"])
	}

	// OpenClaw 2026.9.x rejects provider models without a name.
	if models, _ := anth["models"].([]any); len(models) != 1 || models[0].(map[string]any)["name"] != "claude-sonnet-4-5" {
		t.Errorf("anthropic models = %v, want one entry named after its id", anth["models"])
	}

	custom := providers["custom"]
	if custom["api"] != "openai-completions" {
		t.Errorf("default api = %v, want openai-completions", custom["api"])
	}
	if models, ok := custom["models"].([]any); !ok || len(models) != 0 {
		t.Errorf("empty models must marshal as []: %v", custom["models"])
	}
}

// TestBuildProvidersJSON_CodexDeclaresOpenAIResponses guards the codex
// special case: the openai-codex-responses api type is declared to OpenClaw
// as openai-responses so pi-ai skips its client-side JWT decode of apiKey.
func TestBuildProvidersJSON_CodexDeclaresOpenAIResponses(t *testing.T) {
	routing := agentshim.LLMRouting{
		ProxyURL: "http://127.0.0.1:40001",
		Providers: []agentshim.ProviderRoute{
			{Key: "codex", APIKey: "vk-x", APIType: "openai-codex-responses"},
		},
	}
	out, err := BuildProvidersJSON(routing)
	if err != nil {
		t.Fatalf("BuildProvidersJSON: %v", err)
	}
	var providers map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &providers); err != nil {
		t.Fatalf("output not JSON: %v", err)
	}
	if providers["codex"]["api"] != "openai-responses" {
		t.Errorf("codex api = %v, want openai-responses", providers["codex"]["api"])
	}
}

func TestBuildProvidersJSON_Empty(t *testing.T) {
	if out, _ := BuildProvidersJSON(agentshim.LLMRouting{ProxyURL: "http://x"}); out != "" {
		t.Errorf("no providers must yield empty string, got %q", out)
	}
	if out, _ := BuildProvidersJSON(agentshim.LLMRouting{
		Providers: []agentshim.ProviderRoute{{Key: "a"}},
	}); out != "" {
		t.Errorf("no proxy URL must yield empty string, got %q", out)
	}
}

func TestBuildModelsJSON(t *testing.T) {
	if out := BuildModelsJSON(agentshim.LLMRouting{}); out != "" {
		t.Errorf("no default model must yield empty string, got %q", out)
	}
	out := BuildModelsJSON(agentshim.LLMRouting{DefaultModel: "m1"})
	if out != `{"fallbacks":[],"primary":"m1"}` {
		t.Errorf("BuildModelsJSON = %s", out)
	}
}

func TestCapabilities(t *testing.T) {
	caps, err := New(agentshim.InstanceDeps{}).Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if !caps.Chat || !caps.ChatAbort || !caps.SessionReset || !caps.Config ||
		!caps.ConfigureLLM || !caps.Restart || !caps.ControlUI || !caps.Skills {
		t.Errorf("capability flags = %+v", caps)
	}
	file := caps.FindConfigFile("")
	if file == nil || file.Path != ConfigPath || file.Language != "json" || !file.RestartRequired {
		t.Errorf("config file = %+v", file)
	}
	if caps.SessionPersistence != "native" {
		t.Errorf("session persistence = %q", caps.SessionPersistence)
	}
	if len(caps.LLMStyles) != 1 || caps.LLMStyles[0] != "openai" {
		t.Errorf("llm styles = %v", caps.LLMStyles)
	}
}

// TestEventWireFormat pins the JSON the browser receives to the docs/shim.md
// JSONL schema.
func TestEventWireFormat(t *testing.T) {
	s := newSession(nil, "browser")
	s.translate(gwFrame("assistant", "r1", map[string]any{"text": "hi"}))

	cases := []struct {
		frame []byte
		want  string
	}{
		{
			gwFrame("lifecycle", "r1", map[string]any{"phase": "start"}),
			`{"v":1,"event":"start","session":"browser","turn":"r1"}`,
		},
		{
			gwFrame("assistant", "r1", map[string]any{"text": "hi there"}),
			`{"v":1,"event":"assistant","turn":"r1","message_id":"r1","text":"hi there"}`,
		},
		{
			gwFrame("lifecycle", "r1", map[string]any{"phase": "end"}),
			`{"v":1,"event":"end","turn":"r1","text":"hi there","stop_reason":"complete"}`,
		},
	}
	for _, c := range cases {
		ev, ok := s.translate(c.frame)
		if !ok {
			t.Fatalf("frame %s not translated", c.frame)
		}
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(b) != c.want {
			t.Errorf("wire JSON = %s\n            want %s", b, c.want)
		}
	}
}

// forceExec mimics OpenClaw 2026.9.x: plain `gateway stop` is refused with a
// hint to re-run with --force.
type forceExec struct{ mockExec }

func (m *forceExec) ExecOpenclaw(ctx context.Context, args ...string) (string, string, int, error) {
	m.mockExec.ExecOpenclaw(ctx, args...)
	if len(args) == 2 && args[0] == "gateway" && args[1] == "stop" {
		return "", "This stops the operator's running gateway service. Use an isolated dev gateway, or re-run with --force if you really mean it.", 1, nil
	}
	return "", "", 0, nil
}

func TestRestart_RetriesWithForceWhenAsked(t *testing.T) {
	exec := &forceExec{}
	if err := NewWithExec(exec).Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	want := [][]string{{"gateway", "stop"}, {"gateway", "stop", "--force"}}
	if len(exec.calls) != len(want) || strings.Join(exec.calls[1], " ") != "gateway stop --force" {
		t.Errorf("calls = %v, want %v", exec.calls, want)
	}

	// Older OpenClaw: plain stop succeeds, --force is never sent.
	plain := &mockExec{}
	if err := NewWithExec(plain).Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if len(plain.calls) != 1 {
		t.Errorf("calls = %v, want a single plain stop", plain.calls)
	}
}

func TestConfigureLLM_TranscriptionPolicy(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		exec := &mockExec{}
		if err := NewWithExec(exec).ConfigureLLM(context.Background(), agentshim.LLMRouting{AudioTranscription: &enabled}); err != nil {
			t.Fatal(err)
		}
		var ops []struct {
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(exec.calls[0][3]), &ops); err != nil {
			t.Fatal(err)
		}
		found := map[string]json.RawMessage{}
		for _, op := range ops {
			found[op.Path] = op.Value
		}
		if string(found["tools.media.audio.enabled"]) != map[bool]string{true: "true", false: "false"}[enabled] {
			t.Fatalf("ops: %s", exec.calls[0][3])
		}
		if _, ok := found["tools.media.models"]; ok != enabled {
			t.Fatalf("ops: %s", exec.calls[0][3])
		}
	}
}

func TestBuildProvidersJSON_ModelMetadata(t *testing.T) {
	routing := agentshim.LLMRouting{ProxyURL: "http://127.0.0.1:42", Providers: []agentshim.ProviderRoute{{Key: "openai", Models: []agentshim.ModelRef{{ID: "m", Name: "Model", API: "openai-responses", Reasoning: true, Input: []string{"text", "image"}, Cost: &agentshim.ModelCost{Input: 1, CacheRead: 2}}}}}}
	out, err := BuildProvidersJSON(routing)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]providerCfg
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	p := got["openai"]
	m := p.Models[0]
	if !p.Request["allowPrivateNetwork"] || m.Name != "Model" || m.API != "openai-responses" || !m.Reasoning || len(m.Input) != 2 || m.Cost == nil || m.Cost.CacheRead != 2 {
		t.Fatalf("provider: %+v model: %+v", p, m)
	}
}
