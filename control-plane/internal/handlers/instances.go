package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gluk-w/claworc/control-plane/internal/agentshim"
	"github.com/gluk-w/claworc/control-plane/internal/agentshim/openclawnative"
	"github.com/gluk-w/claworc/control-plane/internal/analytics"
	"github.com/gluk-w/claworc/control-plane/internal/browserauthn"
	"github.com/gluk-w/claworc/control-plane/internal/config"
	"github.com/gluk-w/claworc/control-plane/internal/database"
	"github.com/gluk-w/claworc/control-plane/internal/internalproxy"
	"github.com/gluk-w/claworc/control-plane/internal/middleware"
	"github.com/gluk-w/claworc/control-plane/internal/orchestrator"
	"github.com/gluk-w/claworc/control-plane/internal/outboundproxy"
	"github.com/gluk-w/claworc/control-plane/internal/sshproxy"
	"github.com/gluk-w/claworc/control-plane/internal/taskmanager"
	"github.com/gluk-w/claworc/control-plane/internal/utils"
	"github.com/go-chi/chi/v5"
)

// startInstanceTask registers a long-running instance operation with the
// TaskManager so it appears in the SSE task stream and toast UI. These
// tasks are not user-cancellable (OnCancel nil per scope decision —
// aborting mid-K8s call is too risky). If TaskMgr is nil (test scaffolding
// without a wired manager), the work falls back to a plain goroutine.
//
// The goroutine bodies still update the instance DB row themselves; the
// task return value is informational for toast UX. We infer "failed" from
// the in-memory status message ("Failed: ...") so the toast turns red.
func startInstanceTask(taskType taskmanager.TaskType, instanceID, userID uint, displayName, title string, work func(ctx context.Context)) {
	startInstanceTaskWithMessage(taskType, instanceID, userID, displayName, title, "", work)
}

// startInstanceTaskWithMessage is like startInstanceTask but also seeds the
// task's `message` (toast description) before Run executes. The toast
// surfaces the description immediately instead of waiting for the first
// h.UpdateMessage from inside the work func.
func startInstanceTaskWithMessage(taskType taskmanager.TaskType, instanceID, userID uint, displayName, title, message string, work func(ctx context.Context)) {
	startInstanceTaskFull(taskType, instanceID, userID, displayName, title, message, nil, work)
}

// startInstanceTaskFull is the most flexible variant: also accepts an
// OnCancel cleanup callback. A non-nil OnCancel marks the task as
// user-cancellable on the SSE/REST surface.
func startInstanceTaskFull(taskType taskmanager.TaskType, instanceID, userID uint, displayName, title, message string, onCancel taskmanager.OnCancel, work func(ctx context.Context)) string {
	if TaskMgr == nil {
		go work(context.Background())
		return ""
	}
	return TaskMgr.Start(taskmanager.StartOpts{
		Type:         taskType,
		InstanceID:   instanceID,
		UserID:       userID,
		ResourceName: displayName,
		Title:        title,
		OnCancel:     onCancel,
		Run: func(ctx context.Context, h *taskmanager.Handle) error {
			if message != "" {
				h.UpdateMessage(message)
			}
			work(ctx)
			if msg := getStatusMessage(instanceID); strings.HasPrefix(msg, "Failed") {
				return fmt.Errorf("%s", msg)
			}
			return nil
		},
	})
}

// callerID returns the authenticated caller's user ID, or 0 if no user is
// in context. Used to stamp UserID onto tasks for visibility filtering.
func callerID(r *http.Request) uint {
	if u := middleware.GetUser(r); u != nil {
		return u.ID
	}
	return 0
}

// In-memory status messages for instance creation progress.
var statusMessages sync.Map

func setStatusMessage(id uint, msg string) { statusMessages.Store(id, msg) }
func clearStatusMessage(id uint)           { statusMessages.Delete(id) }
func getStatusMessage(id uint) string {
	if v, ok := statusMessages.Load(id); ok {
		return v.(string)
	}
	return ""
}

type modelsConfig struct {
	Disabled []string `json:"disabled"`
	Extra    []string `json:"extra"`
}

type instanceCreateRequest struct {
	DisplayName          string                        `json:"display_name"`
	CPURequest           string                        `json:"cpu_request"`
	CPULimit             string                        `json:"cpu_limit"`
	MemoryRequest        string                        `json:"memory_request"`
	MemoryLimit          string                        `json:"memory_limit"`
	StorageHomebrew      string                        `json:"storage_homebrew"`
	StorageHome          string                        `json:"storage_home"`
	BraveAPIKey          *string                       `json:"brave_api_key"`
	SearchProvider       *string                       `json:"search_provider"` // "" = inherit; "brave" pins Brave
	Models               *modelsConfig                 `json:"models"`
	DefaultModel         string                        `json:"default_model"`
	ContainerImage       *string                       `json:"container_image"`
	VNCResolution        *string                       `json:"vnc_resolution"`
	Timezone             *string                       `json:"timezone"`
	UserAgent            *string                       `json:"user_agent"`
	EnabledProviders     []uint                        `json:"enabled_providers"`
	EnvVarsSet           map[string]string             `json:"env_vars_set"`
	Slack                *instanceSlackCreateRequest   `json:"slack"`
	Discord              *instanceDiscordCreateRequest `json:"discord"`
	BrowserProvider      *string                       `json:"browser_provider"`
	BrowserImage         *string                       `json:"browser_image"`
	BrowserIdleMinutes   *int                          `json:"browser_idle_minutes"`
	BrowserStorage       *string                       `json:"browser_storage"`
	BrowserEnabled       *bool                         `json:"browser_enabled"` // nil = enabled (default)
	TeamID               *uint                         `json:"team_id"`
	AgentType            string                        `json:"agent_type"`            // "" defaults to "openclaw"; validated via agentshim registry
	VirtualAuthenticator *string                       `json:"virtual_authenticator"` // "" | "platform" | "security_key" | "both"
	ProxyMode            *string                       `json:"proxy_mode"`            // "inherit" (default) | "custom" | "off"
	ProxyURL             *string                       `json:"proxy_url"`             // used when proxy_mode is "custom"
	// Pod placement overrides (admin only). nil means "use the configured
	// global default" (resolvePlacementDefaults); an explicit value, including
	// an empty map/slice, overrides it for this instance from creation.
	PodAnnotations *map[string]string         `json:"pod_annotations"`
	NodeSelector   *map[string]string         `json:"node_selector"`
	Tolerations    *[]orchestrator.Toleration `json:"tolerations"`
	Affinity       *string                    `json:"affinity"`
	// ServiceAccountAnnotations and Ports (admin only). Same nil-means-default
	// semantics as the placement fields above.
	ServiceAccountAnnotations *map[string]string       `json:"service_account_annotations"`
	Ports                     *[]orchestrator.PortSpec `json:"ports"`
	// SecretGrants configures this instance's OpenBao access to named shared
	// secret sets (in addition to its own always-on agent namespace) at
	// creation time (admin only). Empty/omitted = no shared-set access
	// beyond the agent's own namespace.
	SecretGrants []database.SecretGrant `json:"secret_grants"`
	// ConnectorMCPEnabled/ConnectorAdminAccessEnabled opt this instance into
	// the managed OpenConnector integration at creation time (both admin
	// only, same posture as SecretGrants above -- these decide what this
	// agent can reach). Omitted/false = no connector access, matching the
	// strict-opt-in default (see Instance.ConnectorMCPEnabled).
	ConnectorMCPEnabled         bool `json:"connector_mcp_enabled"`
	ConnectorAdminAccessEnabled bool `json:"connector_admin_access_enabled"`
}

type modelsResponse struct {
	Effective        []string `json:"effective"`
	DisabledDefaults []string `json:"disabled_defaults"`
	Extra            []string `json:"extra"`
}

type instanceResponse struct {
	DockerSocketEnabled         bool                       `json:"docker_socket_enabled"`
	ID                          uint                       `json:"id"`
	Name                        string                     `json:"name"`
	DisplayName                 string                     `json:"display_name"`
	Status                      string                     `json:"status"`
	CPURequest                  string                     `json:"cpu_request"`
	CPULimit                    string                     `json:"cpu_limit"`
	MemoryRequest               string                     `json:"memory_request"`
	MemoryLimit                 string                     `json:"memory_limit"`
	StorageHomebrew             string                     `json:"storage_homebrew"`
	StorageHome                 string                     `json:"storage_home"`
	HasBraveOverride            bool                       `json:"has_brave_override"`
	SearchProvider              string                     `json:"search_provider"` // "" = inherit
	EffectiveSearchProvider     string                     `json:"effective_search_provider"`
	Models                      *modelsResponse            `json:"models"`
	DefaultModel                string                     `json:"default_model"`
	ContainerImage              *string                    `json:"container_image"`
	HasImageOverride            bool                       `json:"has_image_override"`
	VNCResolution               *string                    `json:"vnc_resolution"`
	HasResolutionOverride       bool                       `json:"has_resolution_override"`
	Timezone                    *string                    `json:"timezone"`
	HasTimezoneOverride         bool                       `json:"has_timezone_override"`
	UserAgent                   *string                    `json:"user_agent"`
	HasUserAgentOverride        bool                       `json:"has_user_agent_override"`
	EnvVars                     map[string]string          `json:"env_vars"`
	HasEnvOverride              bool                       `json:"has_env_override"`
	RequiresRestart             bool                       `json:"requires_restart,omitempty"`
	Restarting                  bool                       `json:"restarting,omitempty"`
	LiveImageInfo               *string                    `json:"live_image_info,omitempty"`
	StatusMessage               string                     `json:"status_message,omitempty"`
	AllowedSourceIPs            string                     `json:"allowed_source_ips"`
	EnabledProviders            []uint                     `json:"enabled_providers"`
	InstanceProviders           []providerResp             `json:"instance_providers"`
	ControlURL                  string                     `json:"control_url"`
	GatewayToken                string                     `json:"gateway_token"`
	SortOrder                   int                        `json:"sort_order"`
	CreatedAt                   string                     `json:"created_at"`
	UpdatedAt                   string                     `json:"updated_at"`
	IsLegacyEmbedded            bool                       `json:"is_legacy_embedded"`
	BrowserProvider             string                     `json:"browser_provider,omitempty"`
	BrowserImage                string                     `json:"browser_image,omitempty"`
	BrowserIdleMinutes          *int                       `json:"browser_idle_minutes,omitempty"`
	BrowserStorage              string                     `json:"browser_storage,omitempty"`
	BrowserActive               bool                       `json:"browser_active"`
	TeamID                      uint                       `json:"team_id"`
	PodAnnotations              map[string]string          `json:"pod_annotations"`
	NodeSelector                map[string]string          `json:"node_selector"`
	Tolerations                 []orchestrator.Toleration  `json:"tolerations"`
	Affinity                    string                     `json:"affinity"`
	ServiceAccountAnnotations   map[string]string          `json:"service_account_annotations"`
	Ports                       []orchestrator.PortSpec    `json:"ports"`
	SecretGrants                []database.SecretGrant     `json:"secret_grants"`
	HasOpenbaoAccess            bool                       `json:"has_openbao_access"`
	ConnectorMCPEnabled         bool                       `json:"connector_mcp_enabled"`
	ConnectorAdminAccessEnabled bool                       `json:"connector_admin_access_enabled"`
	HasConnectorAccess          bool                       `json:"has_connector_access"`
	AgentType                   string                     `json:"agent_type"`
	AgentDisplayName            string                     `json:"agent_display_name"`
	HasControlUI                bool                       `json:"has_control_ui"`
	AgentCapabilities           *agentCapabilitiesResponse `json:"agent_capabilities,omitempty"`
	VirtualAuthenticator        string                     `json:"virtual_authenticator"`
	ProxyMode                   string                     `json:"proxy_mode"`
	ProxyURL                    string                     `json:"proxy_url"` // password masked
}

func generateName(displayName string) string {
	name := strings.ToLower(displayName)
	name = regexp.MustCompile(`[\s_]+`).ReplaceAllString(name, "-")
	name = regexp.MustCompile(`[^a-z0-9-]`).ReplaceAllString(name, "")
	name = strings.Trim(name, "-")
	name = "bot-" + name
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

func generateToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func formatTimestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

func parseModelsConfig(raw string) modelsConfig {
	var mc modelsConfig
	if raw != "" {
		json.Unmarshal([]byte(raw), &mc)
	}
	if mc.Disabled == nil {
		mc.Disabled = []string{}
	}
	if mc.Extra == nil {
		mc.Extra = []string{}
	}
	return mc
}

func computeEffectiveModels(mc modelsConfig) []string {
	// Get global default models
	defaultModelsJSON, _ := database.GetSetting("default_models")
	var defaults []string
	if defaultModelsJSON != "" {
		json.Unmarshal([]byte(defaultModelsJSON), &defaults)
	}

	disabledSet := make(map[string]bool)
	for _, d := range mc.Disabled {
		disabledSet[d] = true
	}

	var effective []string
	for _, m := range defaults {
		if !disabledSet[m] {
			effective = append(effective, m)
		}
	}
	effective = append(effective, mc.Extra...)
	if effective == nil {
		effective = []string{}
	}
	return effective
}

// LLMProxyProvider holds the virtual key, API type, and models for an LLM proxy provider.
type LLMProxyProvider struct {
	Key        string
	APIType    string
	BaseURL    string // upstream provider base URL, used to gate host-specific api overrides
	Models     []database.ProviderModel
	CatalogKey string // non-empty for catalog-backed providers (e.g. "openai", "anthropic")
}

// openclawProviderCfg is the JSON shape expected by OpenClaw's models.providers config.
type openclawProviderCfg struct {
	BaseURL string                   `json:"baseUrl"`
	API     string                   `json:"api"`
	APIKey  string                   `json:"apiKey"`
	Models  []database.ProviderModel `json:"models"`
	// Claworc routes provider traffic through its agent-local LLM gateway. This
	// narrow opt-in lets OpenClaw use that configured loopback origin for media
	// uploads as well as chat requests; it does not permit arbitrary private URLs.
	Request map[string]bool `json:"request,omitempty"`
}

// isNativeOpenAIHost reports whether baseURL points at OpenAI's own API host.
// Third-party OpenAI-compatible endpoints (Moonshot, vLLM, LM Studio, LiteLLM
// proxies) commonly implement /v1/chat/completions but not /v1/responses, so
// endpoint overrides that assume OpenAI's native surface must not leak to them.
func isNativeOpenAIHost(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "api.openai.com")
}

// modelDeclaredAPI returns the api adapter OpenClaw should use for one specific
// model, or "" to inherit the provider-level api.
//
// OpenAI's native API rejects function tools sent alongside reasoning_effort on
// /v1/chat/completions. Verified against every gpt-5.x reasoning model in the
// catalog, each returning the same error:
//
//	Function tools with reasoning_effort are not supported for <model> in
//	/v1/chat/completions. To use function tools, use /v1/responses or set
//	reasoning_effort to 'none'.
//
// OpenClaw sends reasoning_effort for any model declared reasoning:true, so a
// provider-wide openai-completions api leaves those models unable to call tools
// at all — and tools are most of what an agent does. Declaring openai-responses
// per model routes exactly those models to /v1/responses while non-reasoning
// entries on the same provider (embeddings, for instance) keep the completions
// endpoint they need.
//
// An explicit per-model api stored on the provider always wins, so an operator
// can override this inference in either direction.
func modelDeclaredAPI(gp LLMProxyProvider, providerAPI string, m database.ProviderModel) string {
	if m.API != "" {
		return m.API
	}
	if providerAPI != "openai-completions" || !m.Reasoning {
		return ""
	}
	if gp.CatalogKey != "openai" || !isNativeOpenAIHost(gp.BaseURL) {
		return ""
	}
	return "openai-responses"
}

// buildOpenClawProvidersJSON builds the models.providers JSON for OpenClaw config.
// It filters catalog providers to only the selected models.
func buildOpenClawProvidersJSON(models []string, gatewayProviders map[string]LLMProxyProvider, gatewayPort int) (string, error) {
	if len(gatewayProviders) == 0 || gatewayPort <= 0 {
		return "", nil
	}

	effectiveSet := make(map[string]struct{}, len(models))
	for _, m := range models {
		effectiveSet[m] = struct{}{}
	}

	providers := make(map[string]openclawProviderCfg, len(gatewayProviders))
	for providerKey, gp := range gatewayProviders {
		apiType := gp.APIType
		if apiType == "" {
			apiType = "openai-completions"
		}
		var gpModels []database.ProviderModel
		if gp.CatalogKey != "" {
			var allModels []database.ProviderModel
			if len(gp.Models) > 0 {
				allModels = gp.Models
			} else {
				allModels = getCatalogModels(gp.CatalogKey)
			}
			for _, m := range allModels {
				if _, ok := effectiveSet[providerKey+"/"+m.ID]; ok {
					gpModels = append(gpModels, m)
				}
			}
			// A provider declared with an empty model list is useless to
			// OpenClaw -- it can't route a single call through it -- and the
			// config shrink that comes with it trips OpenClaw's size-drop
			// write guard, which rejects the whole models.providers write and
			// leaves the agent with `"models": {}`. That is the normal state
			// for a provider nobody has picked models for yet (one that was
			// just added), so declare its full catalog instead of nothing.
			// Restricting which models an agent may actually use is the job of
			// the agents.defaults.models allowlist, not of this declaration.
			if len(gpModels) == 0 {
				gpModels = allModels
			}
		} else if len(gp.Models) > 0 {
			gpModels = gp.Models
		}
		if gpModels == nil {
			gpModels = []database.ProviderModel{}
		}
		// Resolve the per-model api adapter on a copy: gpModels may alias the
		// caller's LLMProxyProvider.Models or a cached catalog slice, and this
		// declaration must not mutate either.
		declaredModels := make([]database.ProviderModel, len(gpModels))
		copy(declaredModels, gpModels)
		for i := range declaredModels {
			declaredModels[i].API = modelDeclaredAPI(gp, apiType, declaredModels[i])
		}
		// Codex declares openai-responses to OpenClaw so pi-ai skips its
		// client-side JWT decode of apiKey. The gateway translates path/auth/SSE
		// upstream. The DB record keeps the codex apiType for gateway routing.
		declaredAPI := apiType
		if declaredAPI == internalproxy.APITypeOpenAICodexResponses {
			declaredAPI = "openai-responses"
		}
		providers[providerKey] = openclawProviderCfg{
			BaseURL: fmt.Sprintf("http://127.0.0.1:%d", gatewayPort),
			API:     declaredAPI,
			APIKey:  gp.Key,
			Models:  declaredModels,
			// The configured provider origin is Claworc's agent-local LLM
			// gateway. Permit this exact loopback route for media uploads too;
			// this does not relax the policy for arbitrary attachment URLs.
			Request: map[string]bool{"allowPrivateNetwork": true},
		}
	}

	b, err := json.Marshal(providers)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// resolveLLMProxyProviders builds the providerKey→LLMProxyProvider map for an instance's enabled
// providers (both global and instance-specific). Each entry includes the virtual auth key,
// API type, and stored model list.

// buildLLMRouting translates the resolved effective models + gateway
// providers into the agent-agnostic LLM routing document (docs/shim.md).
// Catalog providers are filtered to only the selected models; agent-specific
// config shapes (e.g. OpenClaw's models.providers JSON) are produced from
// this document by the agent adapter (see agentshim/openclawnative).
func buildLLMRouting(models []string, gatewayProviders map[string]LLMProxyProvider, gatewayPort int) agentshim.LLMRouting {
	enabled := audioTranscriptionEnabled()
	routing := agentshim.LLMRouting{
		AudioTranscription: &enabled,
		Style:              "openai",
		FallbackModels:     []string{},
	}
	if gatewayPort > 0 {
		routing.ProxyURL = fmt.Sprintf("http://127.0.0.1:%d", gatewayPort)
	}
	if len(models) > 0 {
		routing.DefaultModel = models[0]
		routing.FallbackModels = models[1:]
	}

	if len(gatewayProviders) == 0 || routing.ProxyURL == "" {
		return routing
	}

	effectiveSet := make(map[string]struct{}, len(models))
	for _, m := range models {
		effectiveSet[m] = struct{}{}
	}

	for providerKey, gp := range gatewayProviders {
		apiType := gp.APIType
		if apiType == "" {
			apiType = "openai-completions"
		}
		var gpModels []database.ProviderModel
		if gp.CatalogKey != "" {
			var allModels []database.ProviderModel
			if len(gp.Models) > 0 {
				allModels = gp.Models
			} else {
				allModels = getCatalogModels(gp.CatalogKey)
			}
			for _, m := range allModels {
				if _, ok := effectiveSet[providerKey+"/"+m.ID]; ok {
					gpModels = append(gpModels, m)
				}
			}
			// A provider declared with an empty model list is useless to
			// OpenClaw -- it can't route a single call through it -- and the
			// config shrink that comes with it trips OpenClaw's size-drop
			// write guard, which rejects the whole models.providers write and
			// leaves the agent with `"models": {}`. That is the normal state
			// for a provider nobody has picked models for yet (one that was
			// just added), so declare its full catalog instead of nothing.
			// Restricting which models an agent may actually use is the job of
			// the agents.defaults.models allowlist, not of this declaration.
			if len(gpModels) == 0 {
				gpModels = allModels
			}
		} else if len(gp.Models) > 0 {
			gpModels = gp.Models
		}
		refs := make([]agentshim.ModelRef, 0, len(gpModels))
		for _, m := range gpModels {
			ref := agentshim.ModelRef{
				ID:        m.ID,
				Default:   providerKey+"/"+m.ID == routing.DefaultModel,
				Name:      m.Name,
				API:       modelDeclaredAPI(gp, apiType, m),
				Reasoning: m.Reasoning,
				Input:     append([]string(nil), m.Input...),
			}
			if m.ContextWindow != nil {
				ref.ContextWindow = *m.ContextWindow
			}
			if m.MaxTokens != nil {
				ref.MaxTokens = *m.MaxTokens
			}
			if m.Cost != nil {
				ref.Cost = &agentshim.ModelCost{Input: m.Cost.Input, Output: m.Cost.Output, CacheRead: m.Cost.CacheRead, CacheWrite: m.Cost.CacheWrite}
			}
			refs = append(refs, ref)
		}
		routing.Providers = append(routing.Providers, agentshim.ProviderRoute{
			Key:     providerKey,
			APIKey:  gp.Key,
			APIType: apiType,
			Models:  refs,
		})
	}
	return routing
}

// resolveLLMProviders builds the providerKey→LLMProxyProvider map for an instance's enabled
// providers (both global and instance-specific). Each entry includes the virtual key,
// API type, and stored model list.
func resolveLLMProviders(inst database.Instance) map[string]LLMProxyProvider {
	enabledIDs := parseEnabledProviders(inst.EnabledProviders)
	gatewayKeys := internalproxy.GetInstanceVirtualKeys(inst.ID)

	var providers []database.LLMProvider
	if len(enabledIDs) > 0 {
		database.DB.Where("id IN ?", enabledIDs).Find(&providers)
	}

	// Also load instance-specific providers
	var instProviders []database.LLMProvider
	database.DB.Where("instance_id = ?", inst.ID).Find(&instProviders)
	providers = append(providers, instProviders...)

	if len(providers) == 0 {
		return nil
	}

	result := make(map[string]LLMProxyProvider, len(providers))
	for _, p := range providers {
		gk, ok := gatewayKeys[p.ID]
		if !ok {
			continue
		}
		result[p.Key] = LLMProxyProvider{
			Key:        gk,
			APIType:    p.APIType,
			BaseURL:    p.BaseURL,
			Models:     database.ParseProviderModels(p.Models),
			CatalogKey: p.Provider,
		}
	}
	return result
}

// resolveInstanceModels builds the effective model list for pushing to the running instance.
// If DefaultModel is set and present in the list, it is moved to the front so it becomes the primary model.
func resolveInstanceModels(inst database.Instance) []string {
	mc := parseModelsConfig(inst.ModelsConfig)
	models := computeEffectiveModels(mc)

	if inst.DefaultModel != "" {
		for i, m := range models {
			if m == inst.DefaultModel {
				models = append([]string{m}, append(models[:i:i], models[i+1:]...)...)
				break
			}
		}
	}
	return models
}

func parseEnabledProviders(raw string) []uint {
	if raw == "" || raw == "[]" {
		return []uint{}
	}
	var ids []uint
	json.Unmarshal([]byte(raw), &ids)
	if ids == nil {
		return []uint{}
	}
	return ids
}

// allProviderIDsForInstance returns the union of global enabled provider IDs
// and instance-specific provider IDs. Global providers are filtered through
// the instance's team provider whitelist when one is configured: only
// providers whitelisted for the team flow through. An empty whitelist for
// the team means "no restriction" (all enabled globals pass).
func allProviderIDsForInstance(instID uint, globalEnabledIDs []uint) []uint {
	var inst database.Instance
	if err := database.DB.First(&inst, instID).Error; err != nil {
		return concatUniqueProviderIDs(instID, globalEnabledIDs)
	}
	allowed := globalEnabledIDs
	if inst.TeamID != 0 {
		whitelist, err := database.GetTeamProviderIDs(inst.TeamID)
		if err == nil && len(whitelist) > 0 {
			whiteset := make(map[uint]struct{}, len(whitelist))
			for _, id := range whitelist {
				whiteset[id] = struct{}{}
			}
			filtered := make([]uint, 0, len(globalEnabledIDs))
			for _, id := range globalEnabledIDs {
				if _, ok := whiteset[id]; ok {
					filtered = append(filtered, id)
				}
			}
			allowed = filtered
		}
	}
	return concatUniqueProviderIDs(instID, allowed)
}

func concatUniqueProviderIDs(instID uint, globalIDs []uint) []uint {
	var instProviders []database.LLMProvider
	database.DB.Where("instance_id = ?", instID).Select("id").Find(&instProviders)
	all := append([]uint{}, globalIDs...)
	for _, p := range instProviders {
		all = append(all, p.ID)
	}
	return all
}

func instanceToResponse(inst database.Instance, status string) instanceResponse {
	var containerImage *string
	if inst.ContainerImage != "" {
		containerImage = &inst.ContainerImage
	}
	var vncResolution *string
	if inst.VNCResolution != "" {
		vncResolution = &inst.VNCResolution
	}
	var timezone *string
	if inst.Timezone != "" {
		timezone = &inst.Timezone
	}
	var userAgent *string
	if inst.UserAgent != "" {
		userAgent = &inst.UserAgent
	}
	var gatewayToken string
	if inst.GatewayToken != "" {
		gatewayToken, _ = utils.Decrypt(inst.GatewayToken)
	}

	enabledProviders := parseEnabledProviders(inst.EnabledProviders)

	// Fetch instance-specific providers
	var instProviders []database.LLMProvider
	database.DB.Where("instance_id = ?", inst.ID).Order("id ASC").Find(&instProviders)
	instProviderResps := make([]providerResp, len(instProviders))
	for i, p := range instProviders {
		instProviderResps[i] = toProviderResp(p)
	}

	mc := parseModelsConfig(inst.ModelsConfig)
	effective := computeEffectiveModels(mc)

	envVarsPlain := EnvVarsForResponse(inst.EnvVars)

	var podAnnotations map[string]string
	if inst.PodAnnotations != "" && inst.PodAnnotations != "{}" {
		json.Unmarshal([]byte(inst.PodAnnotations), &podAnnotations)
	}
	if podAnnotations == nil {
		podAnnotations = map[string]string{}
	}
	var nodeSelector map[string]string
	if inst.NodeSelector != "" && inst.NodeSelector != "{}" {
		json.Unmarshal([]byte(inst.NodeSelector), &nodeSelector)
	}
	if nodeSelector == nil {
		nodeSelector = map[string]string{}
	}
	var tolerations []orchestrator.Toleration
	if inst.Tolerations != "" && inst.Tolerations != "[]" {
		json.Unmarshal([]byte(inst.Tolerations), &tolerations)
	}
	if tolerations == nil {
		tolerations = []orchestrator.Toleration{}
	}
	var serviceAccountAnnotations map[string]string
	if inst.ServiceAccountAnnotations != "" && inst.ServiceAccountAnnotations != "{}" {
		json.Unmarshal([]byte(inst.ServiceAccountAnnotations), &serviceAccountAnnotations)
	}
	if serviceAccountAnnotations == nil {
		serviceAccountAnnotations = map[string]string{}
	}
	var ports []orchestrator.PortSpec
	if inst.Ports != "" && inst.Ports != "[]" {
		json.Unmarshal([]byte(inst.Ports), &ports)
	}
	if ports == nil {
		ports = []orchestrator.PortSpec{}
	}

	agentType := inst.EffectiveAgentType()
	agentEntry, agentKnown := agentshim.Get(agentType)
	if !agentKnown {
		agentEntry.DisplayName = agentType // surface the raw type rather than ""
	}

	return instanceResponse{
		ID:                          inst.ID,
		Name:                        inst.Name,
		DisplayName:                 inst.DisplayName,
		Status:                      status,
		StatusMessage:               getStatusMessage(inst.ID),
		CPURequest:                  inst.CPURequest,
		CPULimit:                    inst.CPULimit,
		MemoryRequest:               inst.MemoryRequest,
		MemoryLimit:                 inst.MemoryLimit,
		StorageHomebrew:             inst.StorageHomebrew,
		StorageHome:                 inst.StorageHome,
		HasBraveOverride:            inst.BraveAPIKey != "",
		SearchProvider:              inst.SearchProvider,
		EffectiveSearchProvider:     effectiveSearchProvider(&inst),
		Models:                      &modelsResponse{Effective: effective, DisabledDefaults: mc.Disabled, Extra: mc.Extra},
		DefaultModel:                inst.DefaultModel,
		ContainerImage:              containerImage,
		HasImageOverride:            inst.ContainerImage != "",
		VNCResolution:               vncResolution,
		HasResolutionOverride:       inst.VNCResolution != "",
		Timezone:                    timezone,
		HasTimezoneOverride:         inst.Timezone != "",
		UserAgent:                   userAgent,
		HasUserAgentOverride:        inst.UserAgent != "",
		EnvVars:                     envVarsPlain,
		HasEnvOverride:              len(envVarsPlain) > 0,
		AllowedSourceIPs:            inst.AllowedSourceIPs,
		EnabledProviders:            enabledProviders,
		InstanceProviders:           instProviderResps,
		ControlURL:                  fmt.Sprintf("/openclaw/%d/", inst.ID),
		GatewayToken:                gatewayToken,
		SortOrder:                   inst.SortOrder,
		CreatedAt:                   formatTimestamp(inst.CreatedAt),
		UpdatedAt:                   formatTimestamp(inst.UpdatedAt),
		IsLegacyEmbedded:            database.IsLegacyEmbedded(getEffectiveImage(inst)),
		BrowserProvider:             inst.BrowserProvider,
		BrowserImage:                inst.BrowserImage,
		BrowserIdleMinutes:          inst.BrowserIdleMinutes,
		BrowserStorage:              inst.BrowserStorage,
		BrowserActive:               inst.BrowserActive,
		TeamID:                      inst.TeamID,
		PodAnnotations:              podAnnotations,
		NodeSelector:                nodeSelector,
		Tolerations:                 tolerations,
		Affinity:                    inst.Affinity,
		ServiceAccountAnnotations:   serviceAccountAnnotations,
		Ports:                       ports,
		SecretGrants:                database.ParseSecretGrants(inst.SecretGrants),
		HasOpenbaoAccess:            inst.OpenbaoToken != "",
		DockerSocketEnabled:         inst.DockerSocketEnabled,
		ConnectorMCPEnabled:         inst.ConnectorMCPEnabled,
		ConnectorAdminAccessEnabled: inst.ConnectorAdminAccessEnabled,
		HasConnectorAccess:          inst.ConnectorRuntimeToken != "",
		AgentType:                   agentType,
		AgentDisplayName:            agentEntry.DisplayName,
		HasControlUI:                agentEntry.HasControlUI,
		VirtualAuthenticator:        inst.VirtualAuthenticator,
		ProxyMode:                   proxyModeOrDefault(inst.ProxyMode),
		ProxyURL:                    outboundproxy.MaskEncrypted(inst.ProxyURL),
	}
}

func resolveStatus(inst *database.Instance, orchStatus string) string {
	if inst.Status == "stopping" {
		if orchStatus == "stopped" {
			database.DB.Model(inst).Updates(map[string]interface{}{
				"status":     "stopped",
				"updated_at": time.Now().UTC(),
			})
			return "stopped"
		}
		return "stopping"
	}

	if inst.Status == "error" && orchStatus == "stopped" {
		return "failed"
	}

	if inst.Status == "creating" {
		return "creating"
	}

	if inst.Status != "restarting" {
		return orchStatus
	}

	if orchStatus != "running" {
		return "restarting"
	}

	if !inst.UpdatedAt.IsZero() {
		if time.Since(inst.UpdatedAt) < 15*time.Second {
			return "restarting"
		}
	}

	database.DB.Model(inst).Updates(map[string]interface{}{
		"status":     "running",
		"updated_at": time.Now().UTC(),
	})
	return "running"
}

func getEffectiveImage(inst database.Instance) string {
	if inst.ContainerImage != "" {
		return inst.ContainerImage
	}
	val, err := database.GetSetting("default_container_image")
	if err == nil && val != "" {
		return val
	}
	return ""
}

func getEffectiveResolution(inst database.Instance) string {
	if inst.VNCResolution != "" {
		return inst.VNCResolution
	}
	val, err := database.GetSetting("default_vnc_resolution")
	if err == nil && val != "" {
		return val
	}
	return "1920x1080"
}

func getEffectiveTimezone(inst database.Instance) string {
	if inst.Timezone != "" {
		return inst.Timezone
	}
	val, err := database.GetSetting("default_timezone")
	if err == nil && val != "" {
		return val
	}
	return "America/New_York"
}

func getEffectiveUserAgent(inst database.Instance) string {
	if inst.UserAgent != "" {
		return inst.UserAgent
	}
	val, err := database.GetSetting("default_user_agent")
	if err == nil && val != "" {
		return val
	}
	return ""
}

func proxyModeOrDefault(mode string) string {
	if mode == "" {
		return outboundproxy.ModeInherit
	}
	return mode
}

// restartInstanceAsync restarts a running instance in the background,
// rebuilding its container with current config and shared folder mounts.
// Safe to call for stopped instances (no-op if status is not "running").
func restartInstanceAsync(inst database.Instance, userID uint) {
	restartInstanceAsyncWithToast(inst, userID,
		fmt.Sprintf("Restarting instance %s", inst.DisplayName), "")
}

// restartInstanceAsyncWithToast is like restartInstanceAsync but lets the
// caller customize the toast title and description. Used by flows that
// trigger a restart as a side effect (e.g. shared-folder mount changes).
func restartInstanceAsyncWithToast(inst database.Instance, userID uint, title, message string) {
	orch := orchestrator.Get()
	if orch == nil {
		return
	}
	// Gate on the live container status, never on the status column. The
	// column lags reality: it sits at "creating" for the whole provisioning
	// window, and enrichStatus only ever writes a status back when leaving
	// "restarting" -- a row left at "stopped"/"error" in front of a healthy
	// pod stays that way indefinitely. A raw-column check therefore drops
	// restarts for instances that are genuinely up, silently, which is how an
	// env var saved just after create could never reach its container. Same
	// reasoning as the tunnel reconciler, which deliberately accepts
	// "restarting"/"error" rows (see StartBackgroundManager in main.go).
	statusCtx, cancelStatus := context.WithTimeout(context.Background(), envPropagationTimeout)
	live, err := orch.GetInstanceStatus(statusCtx, inst.Name)
	cancelStatus()
	if err != nil || live != "running" {
		return
	}

	// Stop SSH tunnels; they will be recreated by the background manager
	if SSHMgr != nil {
		SSHMgr.CancelReconnection(inst.ID)
	}
	if TunnelMgr != nil {
		if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
			log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
		}
	}

	database.DB.Model(&inst).Updates(map[string]interface{}{
		"status":     "restarting",
		"updated_at": time.Now().UTC(),
	})

	startInstanceTaskWithMessage(taskmanager.TaskInstanceRestart, inst.ID, userID, inst.DisplayName,
		title, message,
		func(ctx context.Context) {
			params := buildCreateParams(inst)
			// A restart re-creates the container, possibly from a re-pulled
			// image: re-probe the agent afterwards.
			defer invalidateAgentCaches(inst.ID)
			if err := orch.RestartInstance(ctx, inst.Name, params); err != nil {
				log.Printf("Failed to restart instance %d: %s", inst.ID, utils.SanitizeForLog(err.Error()))
				setStatusMessage(inst.ID, fmt.Sprintf("Failed: %v", err))
				database.DB.Model(&database.Instance{}).Where("id = ?", inst.ID).Updates(map[string]interface{}{
					"status":     "error",
					"updated_at": time.Now().UTC(),
				})
			}
		})
}

// injectConnectionSecret ensures the instance has a connection secret (lazily
// generating + persisting one on first use) and injects it as the reserved
// CLAWORC_CONNECTION_SECRET env var. Called on every (re)create so the secret is
// always present in the running container. Best-effort: a failure here only
// means the instance can't reach the Composio broker until the next start.
func injectConnectionSecret(envVars map[string]string, instanceID uint) {
	secret, _, err := internalproxy.EnsureConnectionSecret(instanceID)
	if err != nil {
		log.Printf("Failed to ensure connection secret for instance %d: %v", instanceID, err)
		return
	}
	if secret != "" {
		envVars["CLAWORC_CONNECTION_SECRET"] = secret
	}
}

// instancePlacementFields groups the JSON-encoded placement/service columns
// decoded off an Instance row, shared by buildCreateParams and the initial
// CreateInstance provisioning call (which historically duplicated the
// CreateParams literal instead of calling buildCreateParams - see the
// "single source of truth" comment on the manual-restart handler above - and
// dropped every field only buildCreateParams set as a result).
type instancePlacementFields struct {
	PodAnnotations            map[string]string
	NodeSelector              map[string]string
	Tolerations               []orchestrator.Toleration
	ServiceAccountAnnotations map[string]string
	Ports                     []orchestrator.PortSpec
}

// instancePlacementParams decodes the placement/service columns off inst.
// Resolved once at creation time from the then-current global defaults (see
// resolvePlacementDefaults/resolveServiceDefaults) and stored directly on the
// instance, same as CPURequest/ContainerImage/etc. Read verbatim here, not
// re-merged with whatever the global defaults happen to be *now*: changing
// the global defaults in Settings must not silently change already-running
// agents out from under them (see "Agent Defaults" precedent). Per-instance
// values are only ever changed by an explicit admin edit via UpdateInstance.
func instancePlacementParams(inst database.Instance) instancePlacementFields {
	var f instancePlacementFields
	json.Unmarshal([]byte(inst.PodAnnotations), &f.PodAnnotations)
	json.Unmarshal([]byte(inst.NodeSelector), &f.NodeSelector)
	json.Unmarshal([]byte(inst.Tolerations), &f.Tolerations)
	json.Unmarshal([]byte(inst.ServiceAccountAnnotations), &f.ServiceAccountAnnotations)
	json.Unmarshal([]byte(inst.Ports), &f.Ports)
	return f
}

// applyReservedAgentEnv injects the reserved system env vars for the
// instance's agent type into envVars. Applied after user env vars so they can
// never be shadowed (see ReservedEnvVarNames).
//
// Every agent type gets the shim-contract variables (docs/shim.md):
// CLAWORC_INSTANCE_ID, CLAWORC_AGENT_TOKEN (the same secret that has always
// served as the OpenClaw gateway token), CLAWORC_LLM_PROXY_URL, and
// CLAWORC_INITIAL_LLM_CONFIG (the agentshim.LLMRouting JSON applied by the
// image's configure-llm at first boot). Adapters may register extra legacy
// variables via agentshim.RegisterLegacyEnv (OpenClaw keeps
// OPENCLAW_GATEWAY_TOKEN / OPENCLAW_INITIAL_* for pre-shim images).
func applyReservedAgentEnv(envVars map[string]string, inst database.Instance, agentTokenPlain string) {
	envVars["CLAWORC_INSTANCE_ID"] = fmt.Sprintf("%d", inst.ID)
	injectConnectionSecret(envVars, inst.ID)
	if agentTokenPlain != "" {
		envVars["CLAWORC_AGENT_TOKEN"] = agentTokenPlain
	}
	if config.Cfg.InternalProxyPort > 0 {
		envVars["CLAWORC_LLM_PROXY_URL"] = fmt.Sprintf("http://127.0.0.1:%d", config.Cfg.InternalProxyPort)
	}

	routing := buildLLMRouting(resolveInstanceModels(inst), resolveLLMProviders(inst), config.Cfg.InternalProxyPort)
	// The image can't be probed before it boots, so the first-boot document
	// uses the registry's static styles; ConfigureInstance re-applies the
	// routing with the live meta styles once the agent is up.
	if entry, ok := agentshim.Get(inst.EffectiveAgentType()); ok {
		routing.Style = agentshim.PickLLMStyle(entry.StaticCapabilities.LLMStyles)
	}
	if b, err := json.Marshal(routing); err == nil {
		envVars["CLAWORC_INITIAL_LLM_CONFIG"] = string(b)
	}

	// Adapter-specific backward-compat variables (e.g. OpenClaw's legacy
	// OPENCLAW_* seeds for pre-shim images), registered by the adapter.
	for k, v := range agentshim.LegacyEnv(inst.EffectiveAgentType(), routing, agentTokenPlain) {
		envVars[k] = v
	}

	// Outbound proxy (HTTP_PROXY & co). Applied after user env vars so a
	// configured proxy wins; extends rather than replaces a user NO_PROXY.
	outboundproxy.ApplyAgentEnv(envVars, outboundproxy.Effective(inst))
}

// decryptedGatewayToken returns the instance's decrypted agent auth token,
// or "" when unset/undecryptable.
func decryptedGatewayToken(inst database.Instance) string {
	if inst.GatewayToken == "" {
		return ""
	}
	plain, err := utils.Decrypt(inst.GatewayToken)
	if err != nil {
		return ""
	}
	return plain
}

// buildCreateParams constructs orchestrator.CreateParams from a database Instance.
func buildCreateParams(inst database.Instance) orchestrator.CreateParams {
	envVars := map[string]string{}

	// User-defined env vars (global defaults overridden by per-instance values)
	MergeUserEnvVars(envVars, LoadGlobalEnvVars(), LoadInstanceEnvVars(inst))

	// System env vars — applied last so they cannot be shadowed
	if inst.GatewayToken != "" {
		if plain, err := utils.Decrypt(inst.GatewayToken); err == nil {
			envVars["OPENCLAW_GATEWAY_TOKEN"] = plain
		}
	}
	envVars["CLAWORC_INSTANCE_ID"] = fmt.Sprintf("%d", inst.ID)
	// Slack/Discord config ride env vars so every (re)start reconciles the
	// agent's channels.* blocks from the DB via the boot script.
	if slackEnv := renderInitialSlackEnv(inst); slackEnv != "" {
		envVars["OPENCLAW_INITIAL_SLACK"] = slackEnv
	}
	if discordEnv := renderInitialDiscordEnv(inst); discordEnv != "" {
		envVars["OPENCLAW_INITIAL_DISCORD"] = discordEnv
	}
	// Official external plugins are reconciled by the agent boot script. The
	// marker carries intent without putting provider credentials in config.
	if effectiveSearchProvider(&inst) == "brave" {
		envVars["OPENCLAW_INITIAL_BRAVE_PLUGIN"] = "1"
	}
	if effectiveContextEngine(&inst) == "lossless-claw" {
		globalRaw, _ := database.GetSetting("default_context_engine_settings")
		settings := effectiveLosslessClawSettings(loadLosslessClawSettings(globalRaw), loadLosslessClawSettings(inst.ContextEngineSettings))
		envVars["OPENCLAW_INITIAL_CONTEXT_ENGINE_PLUGIN"] = losslessClawPluginSpec(settings.Version)
	}
	// Brave (or a future managed search provider) key rides the container
	// environment the same way, and the env var is the only place it lives on
	// the agent — the Brave plugin reads BRAVE_API_KEY itself, so the pushed
	// OpenClaw config never references the key (see buildSearchConfig).
	for k, v := range buildSearchEnvVars(&inst) {
		envVars[k] = v
	}
	// OpenConnector runtime token + base URL. Minting the token is a network
	// call (see ensureInstanceConnectorToken) and never happens here --
	// buildCreateParams stays pure and DB-read-only so it is safe to call from
	// the env-drift check. This only ever renders a token the instance row
	// already has.
	for k, v := range buildConnectorEnvVars(&inst) {
		envVars[k] = v
	}
	// OpenConnector admin bearer token, only when this instance's own
	// opt-in (ConnectorAdminAccessEnabled) is on -- independent of, and a
	// materially bigger grant than, buildConnectorEnvVars' scoped runtime
	// token above. Same read-only/DB-only contract.
	for k, v := range buildConnectorAdminEnvVars(&inst) {
		envVars[k] = v
	}
	// OpenBao address + this instance's long-lived token. Same
	// read-only/DB-only contract as buildConnectorEnvVars above.
	for k, v := range buildOpenbaoEnvVars(&inst) {
		envVars[k] = v
	}
	applyReservedAgentEnv(envVars, inst, decryptedGatewayToken(inst))

	placement := instancePlacementParams(inst)

	return orchestrator.CreateParams{
		DockerSocketEnabled:       inst.DockerSocketEnabled,
		Name:                      inst.Name,
		CPURequest:                inst.CPURequest,
		CPULimit:                  inst.CPULimit,
		MemoryRequest:             inst.MemoryRequest,
		MemoryLimit:               inst.MemoryLimit,
		StorageHomebrew:           inst.StorageHomebrew,
		StorageHome:               inst.StorageHome,
		ContainerImage:            getEffectiveImage(inst),
		VNCResolution:             getEffectiveResolution(inst),
		Timezone:                  getEffectiveTimezone(inst),
		UserAgent:                 getEffectiveUserAgent(inst),
		EnvVars:                   envVars,
		PodAnnotations:            placement.PodAnnotations,
		NodeSelector:              placement.NodeSelector,
		Tolerations:               placement.Tolerations,
		Affinity:                  inst.Affinity,
		ServiceAccountAnnotations: placement.ServiceAccountAnnotations,
		Ports:                     placement.Ports,
		SharedFolderMounts:        getSharedFolderMounts(inst.ID),
	}
}

// resolvePlacementDefaults snapshots the current global placement defaults
// (Settings → "Pod Placement") into the JSON-encoded strings stored on a
// newly-created instance. Same "resolve once, at creation" contract as
// resolveDefault for CPU/memory/storage above — never re-read after this.
func resolvePlacementDefaults() (podAnnotations, nodeSelector, tolerations, affinity string) {
	if v, err := database.GetSetting("default_pod_annotations"); err == nil && v != "" && v != "{}" {
		podAnnotations = v
	}
	if v, err := database.GetSetting("default_node_selector"); err == nil && v != "" && v != "{}" {
		nodeSelector = v
	}
	if v, err := database.GetSetting("default_tolerations"); err == nil && v != "" && v != "[]" {
		tolerations = v
	}
	if v, err := database.GetSetting("default_affinity"); err == nil {
		affinity = v
	}
	return
}

// resolveServiceDefaults is resolvePlacementDefaults' counterpart for the
// per-instance ServiceAccount annotations and exposed ports. Split out
// because these are new and unrelated to "placement" - kept as a separate
// function rather than growing resolvePlacementDefaults' already-long
// return list.
func resolveServiceDefaults() (serviceAccountAnnotations, ports string) {
	if v, err := database.GetSetting("default_service_account_annotations"); err == nil && v != "" && v != "{}" {
		serviceAccountAnnotations = v
	}
	if v, err := database.GetSetting("default_ports"); err == nil && v != "" && v != "[]" {
		ports = v
	}
	return
}

// overrideJSON returns the caller-supplied override JSON-encoded, or
// fallback (already JSON, from resolvePlacementDefaults/resolveServiceDefaults)
// when override is nil. Centralizes the "nil means use the resolved default"
// contract shared by all six placement/service fields on create.
func overrideJSON[T any](override *T, fallback string) string {
	if override == nil {
		return fallback
	}
	b, _ := json.Marshal(*override)
	return string(b)
}

func getSharedFolderMounts(instanceID uint) []orchestrator.SharedFolderMount {
	folders, err := database.GetSharedFoldersForInstance(instanceID)
	if err != nil {
		log.Printf("Failed to load shared folder mounts for instance %d: %v", instanceID, err)
		return nil
	}
	var mounts []orchestrator.SharedFolderMount
	for _, sf := range folders {
		mounts = append(mounts, orchestrator.SharedFolderMount{
			VolumeID:  sf.ID,
			MountPath: sf.MountPath,
			HostPath:  sf.HostPath,
			ReadOnly:  sf.ReadOnly,
		})
	}
	return mounts
}

func ListInstances(w http.ResponseWriter, r *http.Request) {
	var instances []database.Instance
	user := middleware.GetUser(r)

	query := database.DB.Order("sort_order ASC, id ASC")

	// Optional ?team_id=N filter, applied for both admins and non-admins.
	if v := r.URL.Query().Get("team_id"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			query = query.Where("team_id = ?", uint(n))
		}
	}

	if user != nil && user.Role != "admin" {
		// Non-admins see the union of (a) all instances of teams they
		// manage, and (b) instances explicitly assigned via UserInstance
		// inside teams where they are a regular user.
		accessible, err := database.AccessibleInstanceIDs(user.ID)
		if err != nil || len(accessible) == 0 {
			writeJSON(w, http.StatusOK, []instanceResponse{})
			return
		}
		query = query.Where("id IN ?", accessible)
	}

	if err := query.Find(&instances).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list instances")
		return
	}

	orch := orchestrator.Get()
	responses := make([]instanceResponse, 0, len(instances))
	for i := range instances {
		orchStatus := "stopped"
		if orch != nil {
			s, _ := orch.GetInstanceStatus(r.Context(), instances[i].Name)
			orchStatus = s
		}
		status := resolveStatus(&instances[i], orchStatus)
		responses = append(responses, instanceToResponse(instances[i], status))
	}

	writeJSON(w, http.StatusOK, responses)
}

func CreateInstance(w http.ResponseWriter, r *http.Request) {
	var body instanceCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if body.DisplayName == "" {
		writeError(w, http.StatusBadRequest, "display_name is required")
		return
	}

	// Agent type: default "openclaw", validated against the static registry.
	if body.AgentType == "" {
		body.AgentType = agentshim.TypeOpenClaw
	}
	if err := agentshim.Validate(body.AgentType); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Target team must be specified. Non-admins must be a manager of it.
	caller := middleware.GetUser(r)
	var teamID uint
	if body.TeamID != nil && *body.TeamID > 0 {
		teamID = *body.TeamID
	}
	if teamID == 0 {
		writeError(w, http.StatusBadRequest, "team_id is required")
		return
	}
	if _, err := database.GetTeam(teamID); err != nil {
		writeError(w, http.StatusBadRequest, "Unknown team")
		return
	}
	if caller != nil && caller.Role != "admin" {
		if !database.IsTeamManager(caller.ID, teamID) {
			writeError(w, http.StatusForbidden, "You must be a manager of the target team to create instances")
			return
		}
	}

	// Set defaults: prefer the configured global default for each resource,
	// falling back to a hardcoded value only if the setting is missing.
	resolveDefault := func(field *string, settingKey, fallback string) {
		if *field != "" {
			return
		}
		if v, err := database.GetSetting(settingKey); err == nil && v != "" {
			*field = v
			return
		}
		*field = fallback
	}
	resolveDefault(&body.CPURequest, "default_cpu_request", "500m")
	resolveDefault(&body.CPULimit, "default_cpu_limit", "2000m")
	resolveDefault(&body.MemoryRequest, "default_memory_request", "1Gi")
	resolveDefault(&body.MemoryLimit, "default_memory_limit", "4Gi")
	resolveDefault(&body.StorageHomebrew, "default_storage_homebrew", "10Gi")
	resolveDefault(&body.StorageHome, "default_storage_home", "10Gi")

	if err := ValidateResourceQuantities(ResourceQuantities{
		CPURequest:      body.CPURequest,
		CPULimit:        body.CPULimit,
		MemoryRequest:   body.MemoryRequest,
		MemoryLimit:     body.MemoryLimit,
		StorageHome:     body.StorageHome,
		StorageHomebrew: body.StorageHomebrew,
	}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	name := generateName(body.DisplayName)

	// Check uniqueness
	var count int64
	database.DB.Model(&database.Instance{}).Where("name = ?", name).Count(&count)
	if count > 0 {
		writeError(w, http.StatusConflict, fmt.Sprintf("Instance name '%s' already exists", name))
		return
	}

	// Encrypt Brave API key (stays as fixed field)
	var encBraveKey string
	if body.BraveAPIKey != nil && *body.BraveAPIKey != "" {
		var err error
		encBraveKey, err = utils.Encrypt(*body.BraveAPIKey)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to encrypt API key")
			return
		}
	}

	var searchProvider string
	if body.SearchProvider != nil {
		if !isValidSearchProvider(*body.SearchProvider) {
			writeError(w, http.StatusBadRequest, "search_provider must be \"\" or \"brave\"")
			return
		}
		searchProvider = *body.SearchProvider
	}

	// Generate gateway token
	gatewayTokenPlain := generateToken()
	encGatewayToken, err := utils.Encrypt(gatewayTokenPlain)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to encrypt gateway token")
		return
	}

	var containerImage string
	if body.ContainerImage != nil {
		containerImage = *body.ContainerImage
	}
	// Image resolution: explicit image → the selected agent type's default
	// (openclaw → legacy default_agent_image; others → default_agent_images
	// map). Existing rows with empty ContainerImage keep resolving via
	// default_container_image (which seeds to the legacy combined image), but
	// any instance created from now on stores the resolved default explicitly.
	if containerImage == "" {
		containerImage = agentshim.DefaultImage(body.AgentType, database.GetSetting)
	}
	var vncResolution string
	if body.VNCResolution != nil {
		vncResolution = *body.VNCResolution
	}
	var timezone string
	if body.Timezone != nil {
		timezone = *body.Timezone
	}
	var userAgent string
	if body.UserAgent != nil {
		userAgent = *body.UserAgent
	}
	var virtualAuthenticator string
	if body.VirtualAuthenticator != nil {
		if !browserauthn.ValidSetting(*body.VirtualAuthenticator) {
			writeError(w, http.StatusBadRequest, "Invalid virtual_authenticator (use \"\", platform, security_key or both)")
			return
		}
		virtualAuthenticator = *body.VirtualAuthenticator
	}
	var proxyMode, proxyURL string
	if body.ProxyMode != nil {
		proxyMode = *body.ProxyMode
	}
	if !outboundproxy.ValidMode(proxyMode) {
		writeError(w, http.StatusBadRequest, "Invalid proxy_mode (use inherit, custom or off)")
		return
	}
	if proxyMode == outboundproxy.ModeCustom {
		submitted := ""
		if body.ProxyURL != nil {
			submitted = *body.ProxyURL
		}
		enc, _, err := outboundproxy.PrepareUpdate(submitted, "")
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if enc == "" {
			writeError(w, http.StatusBadRequest, "proxy_url is required when proxy_mode is custom")
			return
		}
		proxyURL = enc
	}
	var browserProvider, browserImage, browserStorage string
	var browserIdleMinutes *int
	if body.BrowserProvider != nil {
		browserProvider = *body.BrowserProvider
	}
	if body.BrowserImage != nil {
		browserImage = *body.BrowserImage
	}
	if body.BrowserStorage != nil {
		browserStorage = *body.BrowserStorage
	}
	if body.BrowserIdleMinutes != nil {
		browserIdleMinutes = body.BrowserIdleMinutes
	}
	if body.BrowserEnabled != nil && !*body.BrowserEnabled {
		writeError(w, http.StatusGone, "browser_enabled gate is no longer supported")
		return
	}
	browserEnabled := true

	// Serialize models config
	var modelsConfigJSON string
	if body.Models != nil {
		if body.Models.Disabled == nil {
			body.Models.Disabled = []string{}
		}
		if body.Models.Extra == nil {
			body.Models.Extra = []string{}
		}
		b, _ := json.Marshal(body.Models)
		modelsConfigJSON = string(b)
	} else {
		modelsConfigJSON = "{}"
	}

	// Serialize enabled providers
	enabledProviders := body.EnabledProviders
	if enabledProviders == nil {
		enabledProviders = []uint{}
	}
	enabledProvidersJSON, _ := json.Marshal(enabledProviders)

	// Slack connection: validate the structured config and fold the tokens
	// into the env-vars set so they ride the existing encrypted storage and
	// injection path (OpenClaw reads SLACK_BOT_TOKEN/SLACK_APP_TOKEN from the
	// environment when the config fields are unset).
	slackConfigJSON := ""
	if body.Slack != nil {
		slackCfg := body.Slack.instanceSlackConfig
		if slackCfg.Channels == nil {
			slackCfg.Channels = []slackChannelEntry{}
		}
		if err := validateSlackConfig(&slackCfg); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		b, _ := json.Marshal(slackCfg)
		slackConfigJSON = string(b)
		if body.Slack.BotToken != "" || body.Slack.AppToken != "" {
			if body.EnvVarsSet == nil {
				body.EnvVarsSet = map[string]string{}
			}
			if body.Slack.BotToken != "" {
				body.EnvVarsSet[slackBotTokenEnvVar] = body.Slack.BotToken
			}
			if body.Slack.AppToken != "" {
				body.EnvVarsSet[slackAppTokenEnvVar] = body.Slack.AppToken
			}
		}
	}

	// Discord connection: same pattern as Slack above, with a single bot
	// token riding the encrypted env-vars path as DISCORD_BOT_TOKEN.
	discordConfigJSON := ""
	if body.Discord != nil {
		discordCfg := body.Discord.instanceDiscordConfig
		if discordCfg.Channels == nil {
			discordCfg.Channels = []discordChannelRule{}
		}
		if err := validateDiscordConfig(&discordCfg); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		b, _ := json.Marshal(discordCfg)
		discordConfigJSON = string(b)
		if body.Discord.BotToken != "" {
			if body.EnvVarsSet == nil {
				body.EnvVarsSet = map[string]string{}
			}
			body.EnvVarsSet[discordBotTokenEnvVar] = body.Discord.BotToken
		}
	}

	// Serialize (and encrypt) user-supplied env vars
	envVarsJSON := "{}"
	if len(body.EnvVarsSet) > 0 {
		encoded, err := UpsertEncryptedEnvVarsJSON("{}", body.EnvVarsSet, nil)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		envVarsJSON = encoded
	}

	// Compute next sort_order
	var maxSortOrder int
	database.DB.Model(&database.Instance{}).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxSortOrder)

	// Pod placement / ServiceAccount / port overrides (admin only). A
	// non-admin manager creating an instance falls through to the resolved
	// global defaults for all six fields, same as if they'd sent nothing.
	if body.PodAnnotations != nil || body.NodeSelector != nil || body.Tolerations != nil || body.Affinity != nil ||
		body.ServiceAccountAnnotations != nil || body.Ports != nil {
		if caller == nil || caller.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can set pod placement, service account, or port overrides")
			return
		}
	}

	defaultPodAnnotations, defaultNodeSelector, defaultTolerations, defaultAffinity := resolvePlacementDefaults()
	defaultServiceAccountAnnotations, defaultPorts := resolveServiceDefaults()

	podAnnotations := overrideJSON(body.PodAnnotations, defaultPodAnnotations)
	nodeSelector := overrideJSON(body.NodeSelector, defaultNodeSelector)
	tolerations := overrideJSON(body.Tolerations, defaultTolerations)
	affinity := defaultAffinity
	if body.Affinity != nil {
		affinity = *body.Affinity
	}
	serviceAccountAnnotations := overrideJSON(body.ServiceAccountAnnotations, defaultServiceAccountAnnotations)
	ports := overrideJSON(body.Ports, defaultPorts)

	// OpenBao secret grants (admin only, same posture as EnabledProviders --
	// this decides what secrets the agent can read/write). Non-admins
	// creating an instance simply get no grants, same as if they'd sent
	// nothing; only explicit non-empty input from an admin is honored.
	var secretGrantsJSON string
	if len(body.SecretGrants) > 0 {
		if caller == nil || caller.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can set secret grants")
			return
		}
		for _, g := range body.SecretGrants {
			if g.Capability != "read" && g.Capability != "write" {
				writeError(w, http.StatusBadRequest, "secret grant capability must be \"read\" or \"write\"")
				return
			}
		}
		secretGrantsJSON = database.EncodeSecretGrants(body.SecretGrants)
	} else {
		secretGrantsJSON = database.EncodeSecretGrants(nil)
	}

	// OpenConnector opt-ins (admin only, same posture as SecretGrants --
	// ConnectorAdminAccessEnabled in particular hands the agent the shared
	// connector's admin bearer token, a materially bigger grant than a
	// scoped runtime token). Non-admins creating an instance simply get
	// neither opt-in, same as if they'd sent nothing.
	if body.ConnectorMCPEnabled || body.ConnectorAdminAccessEnabled {
		if caller == nil || caller.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can enable OpenConnector access")
			return
		}
	}

	inst := database.Instance{
		Name:                        name,
		DisplayName:                 body.DisplayName,
		Status:                      "creating",
		ConnectorMCPEnabled:         body.ConnectorMCPEnabled,
		ConnectorAdminAccessEnabled: body.ConnectorAdminAccessEnabled,
		CPURequest:                  body.CPURequest,
		CPULimit:                    body.CPULimit,
		MemoryRequest:               body.MemoryRequest,
		MemoryLimit:                 body.MemoryLimit,
		StorageHomebrew:             body.StorageHomebrew,
		StorageHome:                 body.StorageHome,
		BraveAPIKey:                 encBraveKey,
		SearchProvider:              searchProvider,
		ContainerImage:              containerImage,
		VNCResolution:               vncResolution,
		Timezone:                    timezone,
		UserAgent:                   userAgent,
		GatewayToken:                encGatewayToken,
		ModelsConfig:                modelsConfigJSON,
		DefaultModel:                body.DefaultModel,
		EnabledProviders:            string(enabledProvidersJSON),
		EnvVars:                     envVarsJSON,
		SlackConfig:                 slackConfigJSON,
		DiscordConfig:               discordConfigJSON,
		SortOrder:                   maxSortOrder + 1,
		BrowserProvider:             browserProvider,
		BrowserImage:                browserImage,
		BrowserIdleMinutes:          browserIdleMinutes,
		BrowserStorage:              browserStorage,
		BrowserEnabled:              browserEnabled,
		TeamID:                      teamID,
		PodAnnotations:              podAnnotations,
		NodeSelector:                nodeSelector,
		Tolerations:                 tolerations,
		Affinity:                    affinity,
		ServiceAccountAnnotations:   serviceAccountAnnotations,
		Ports:                       ports,
		SecretGrants:                secretGrantsJSON,
		AgentType:                   body.AgentType,
		VirtualAuthenticator:        virtualAuthenticator,
		ProxyMode:                   proxyMode,
		ProxyURL:                    proxyURL,
	}

	if err := database.DB.Create(&inst).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create instance")
		return
	}
	// GORM's `default:true` on BrowserEnabled overrides an explicit `false`
	// passed in via Create (false is the Go zero value, so the column is
	// omitted from the INSERT and the DB-level default kicks in). Patch it
	// after Create — same workaround as BrowserActive in CloneInstance.
	if !browserEnabled {
		database.DB.Model(&inst).Update("browser_enabled", false)
		inst.BrowserEnabled = false
	}

	// Auto-assign the new instance to the creator if they are a non-admin user.
	// Admins implicitly access all instances and don't need a UserInstance row.
	if caller := middleware.GetUser(r); caller != nil && caller.Role != "admin" {
		if err := database.DB.Create(&database.UserInstance{UserID: caller.ID, InstanceID: inst.ID}).Error; err != nil {
			log.Printf("Failed to auto-assign instance %d to creator %d: %s", inst.ID, caller.ID, utils.SanitizeForLog(err.Error()))
		}
	}

	// Pre-create virtual keys so we can pass initial config to the container.
	// This eliminates the race where messages arrive before providers are configured.
	allIDs := allProviderIDsForInstance(inst.ID, enabledProviders)
	if err := internalproxy.EnsureKeysForInstance(inst.ID, allIDs); err != nil {
		log.Printf("Failed to ensure LLM gateway keys for instance %d: %s", inst.ID, utils.SanitizeForLog(err.Error()))
	}
	models := resolveInstanceModels(inst)
	gatewayProviders := resolveLLMProviders(inst)

	// Launch container creation asynchronously (image pull can take minutes).
	// callerID is read here, not inside the closure: r is not safe to touch
	// once the request has been answered.
	creatorID := callerID(r)
	startInstanceTask(taskmanager.TaskInstanceCreate, inst.ID, creatorID, inst.DisplayName,
		fmt.Sprintf("Creating instance %s", inst.DisplayName),
		func(ctx context.Context) {
			orch := orchestrator.Get()
			if orch == nil {
				setStatusMessage(inst.ID, "Failed: no orchestrator available")
				database.DB.Model(&inst).Update("status", "error")
				return
			}

			// Re-read the row before building the spec. This closure captured
			// inst by value when the task was queued, and provisioning takes
			// as long as an image pull -- anything written in that window (a
			// Discord/Slack token, an env var, a placement edit) would
			// otherwise be built into a container that never sees it, while
			// the write itself found the row still at status "creating" and
			// skipped its own propagation. The database is the source of
			// truth for the spec; the captured copy is only a starting point.
			fresh := inst
			if err := database.DB.First(&fresh, inst.ID).Error; err != nil {
				log.Printf("Failed to re-read instance %d before provisioning, using the captured row: %s",
					inst.ID, utils.SanitizeForLog(err.Error()))
				fresh = inst
			}

			// Mint a scoped OpenConnector runtime token before building the
			// spec, if the feature is enabled and this instance doesn't have
			// one yet. Best-effort: buildConnectorEnvVars just renders
			// whatever fresh.ConnectorRuntimeToken already holds, so a mint
			// failure here only means the agent boots without connector
			// access this time - not a create failure.
			ensureInstanceConnectorToken(ctx, &fresh)
			// Same reasoning for OpenBao: mint a long-lived token + policy
			// (from any secret_grants sent at creation) before building the
			// spec, if the feature is enabled and this instance doesn't have
			// one yet. Best-effort.
			ensureInstanceOpenbaoToken(ctx, &fresh)

			// buildCreateParams is the single source of truth for CreateParams
			// (it merges global + per-instance env vars, then applies the
			// reserved system vars). The inline literal this replaced had
			// already drifted from it once - see the comment on
			// instancePlacementFields.
			params := buildCreateParams(fresh)
			if gatewayTokenPlain != "" {
				params.EnvVars["OPENCLAW_GATEWAY_TOKEN"] = gatewayTokenPlain
			}
			params.OnProgress = func(msg string) { setStatusMessage(inst.ID, msg) }

			err := orch.CreateInstance(ctx, params)
			if err != nil {
				log.Printf("Failed to create container resources for %s: %s", utils.SanitizeForLog(name), utils.SanitizeForLog(err.Error()))
				setStatusMessage(inst.ID, fmt.Sprintf("Failed: %v", err))
				database.DB.Model(&inst).Update("status", "error")
				return
			}
			clearStatusMessage(inst.ID)
			database.DB.Model(&inst).Updates(map[string]interface{}{
				"status":     "running",
				"updated_at": time.Now().UTC(),
			})

			// Reconcile models and providers via SSH (handles any config that couldn't
			// be passed via env vars, and restarts the gateway for a clean state)
			database.DB.First(&inst, inst.ID)
			sshClient, err := SSHMgr.WaitForSSH(ctx, inst.ID, 120*time.Second)
			if err != nil {
				log.Printf("Failed to get SSH connection for instance %d during configure: %v", inst.ID, err)
				return
			}
			ConfigureInstance(ctx, orch, inst.ID, inst.Name, models, gatewayProviders, config.Cfg.InternalProxyPort)
			deployActiveConnectionSkills(inst.ID)
			// Seed the builtin memory config (search provider/knobs,
			// shared-folder extraPaths) so first boot matches the resolved
			// defaults + overrides.
			if inst.EffectiveAgentType() == agentshim.TypeOpenClaw {
				applyMemoryConfig(ctx, openclawnative.NewSSHInstance(sshClient), inst.Name, buildMemoryConfig(&inst))
				// Seed the search-provider config (Brave plugin install + config, or
				// nothing when no managed provider is selected) so first boot matches
				// the resolved defaults + overrides. BRAVE_API_KEY itself already rode
				// the container env via buildCreateParams above.
				applySearchConfig(ctx, openclawnative.NewSSHInstance(sshClient), inst.Name, &inst)
				// Seed mcp.servers.open-connector when this instance opted into
				// ConnectorMCPEnabled at creation and a token was minted above (see
				// ensureInstanceConnectorToken(ctx, &fresh) call before buildCreateParams);
				// no-ops (unsets, harmlessly) otherwise.
				applyConnectorMCPConfig(ctx, openclawnative.NewSSHInstance(sshClient), inst.Name, &inst)
			}

			// Final catch for the provisioning window. Everything written to
			// the row before the spec was built is already in the container
			// (see the re-read above), but a save that landed *between* the
			// spec build and now found the instance mid-create and skipped its
			// own propagation. SSH is up by this point, so the pod is ready
			// and a drift check is meaningful; it no-ops when nothing was
			// missed, which is the common case.
			if EnsureEnvPropagated(ctx, inst, creatorID) {
				log.Printf("Instance %d: restarting to apply env vars saved during provisioning", inst.ID)
			}

			// Channels configured at create time need their plugin on the
			// agent: Slack and Discord ship as separate npm packages that the
			// agent image does not install (see docs/channel-plugins.md).
			// Both calls no-op when the channel is off or the plugin is
			// already present.
			if cfg, ok := parseSlackConfig(inst.SlackConfig); ok && cfg.Enabled {
				EnsureChannelPluginInstalled(inst.ID, inst.Name, "slack")
			}
			if cfg, ok := parseDiscordConfig(inst.DiscordConfig); ok && cfg.Enabled {
				EnsureChannelPluginInstalled(inst.ID, inst.Name, "discord")
			}
		})

	var totalInstances int64
	database.DB.Model(&database.Instance{}).Count(&totalInstances)
	providerAliases := make([]string, 0, len(gatewayProviders))
	for alias := range gatewayProviders {
		providerAliases = append(providerAliases, alias)
	}
	primaryModel := ""
	primaryProvider := ""
	if len(models) > 0 {
		primaryModel = models[0]
		if len(providerAliases) > 0 {
			primaryProvider = providerAliases[0]
		}
	}
	analytics.Track(r.Context(), analytics.EventInstanceCreated, map[string]any{
		"total_instances":  totalInstances,
		"instance_id":      inst.ID,
		"provider_aliases": providerAliases,
		"cpu_limit":        inst.CPULimit,
		"memory_limit":     inst.MemoryLimit,
		"model":            primaryModel,
		"provider_name":    primaryProvider,
	})

	writeJSON(w, http.StatusCreated, instanceToResponse(inst, "creating"))
}

func GetInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	orch := orchestrator.Get()
	orchStatus := "stopped"
	if orch != nil {
		orchStatus, _ = orch.GetInstanceStatus(r.Context(), inst.Name)
	}
	status := resolveStatus(&inst, orchStatus)
	resp := instanceToResponse(inst, status)
	// Agent capabilities — detail responses only. Live (the agent's shim
	// meta, cached) when the instance is running and reachable; otherwise the
	// static registry placeholder for its type.
	if caps, ok := liveAgentCapabilities(r.Context(), inst, status); ok {
		resp.AgentCapabilities = toAgentCapabilitiesResponse(caps)
		resp.HasControlUI = caps.ControlUI
	} else if entry, ok := agentshim.Get(inst.EffectiveAgentType()); ok {
		resp.AgentCapabilities = toAgentCapabilitiesResponse(entry.StaticCapabilities)
	}
	if orch != nil {
		if info, err := orch.GetInstanceImageInfo(r.Context(), inst.Name); err == nil && info != "" {
			resp.LiveImageInfo = &info
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type instanceUpdateRequest struct {
	DockerSocketEnabled       *bool                      `json:"docker_socket_enabled"`
	AgentType                 *string                    `json:"agent_type"` // validated via agentshim registry
	BraveAPIKey               *string                    `json:"brave_api_key"`
	SearchProvider            *string                    `json:"search_provider"` // "" clears the override; "brave" pins Brave
	Models                    *modelsConfig              `json:"models"`
	DefaultModel              *string                    `json:"default_model"`
	Timezone                  *string                    `json:"timezone"`
	UserAgent                 *string                    `json:"user_agent"`
	VirtualAuthenticator      *string                    `json:"virtual_authenticator"` // "" | "platform" | "security_key" | "both"
	ProxyMode                 *string                    `json:"proxy_mode"`            // "inherit" | "custom" | "off"
	ProxyURL                  *string                    `json:"proxy_url"`             // masked value echoed back = unchanged
	AllowedSourceIPs          *string                    `json:"allowed_source_ips"`    // admin only: comma-separated IPs/CIDRs
	EnabledProviders          *[]uint                    `json:"enabled_providers"`     // admin only: LLM gateway provider IDs
	DisplayName               *string                    `json:"display_name"`          // admin only
	CPURequest                *string                    `json:"cpu_request"`           // admin only
	CPULimit                  *string                    `json:"cpu_limit"`             // admin only
	MemoryRequest             *string                    `json:"memory_request"`        // admin only
	MemoryLimit               *string                    `json:"memory_limit"`          // admin only
	VNCResolution             *string                    `json:"vnc_resolution"`        // admin only
	EnvVarsSet                map[string]string          `json:"env_vars_set"`
	EnvVarsUnset              []string                   `json:"env_vars_unset"`
	BrowserProvider           *string                    `json:"browser_provider"`            // non-legacy only
	BrowserImage              *string                    `json:"browser_image"`               // non-legacy only
	BrowserIdleMinutes        *int                       `json:"browser_idle_minutes"`        // non-legacy only; null = global default
	BrowserStorage            *string                    `json:"browser_storage"`             // non-legacy only
	TeamID                    *uint                      `json:"team_id"`                     // admin or manager of both source+target
	PodAnnotations            *map[string]string         `json:"pod_annotations"`             // admin only
	NodeSelector              *map[string]string         `json:"node_selector"`               // admin only
	Tolerations               *[]orchestrator.Toleration `json:"tolerations"`                 // admin only
	Affinity                  *string                    `json:"affinity"`                    // admin only; raw JSON
	ServiceAccountAnnotations *map[string]string         `json:"service_account_annotations"` // admin only
	Ports                     *[]orchestrator.PortSpec   `json:"ports"`                       // admin only
	// SecretGrants configures this instance's OpenBao access to named shared
	// secret sets (admin only). nil = leave unchanged; an explicit (including
	// empty) slice replaces the set.
	SecretGrants *[]database.SecretGrant `json:"secret_grants"`
	// ConnectorMCPEnabled/ConnectorAdminAccessEnabled (admin only) opt this
	// instance into/out of the managed OpenConnector integration. nil = leave
	// unchanged.
	ConnectorMCPEnabled         *bool `json:"connector_mcp_enabled"`
	ConnectorAdminAccessEnabled *bool `json:"connector_admin_access_enabled"`
}

func UpdateInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	var body instanceUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	socketChanged := false
	// This grants control of the Docker host, not merely access to a toolchain.
	// Validate before applying any other updates to avoid partial unauthorized edits.
	if body.DockerSocketEnabled != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can configure Docker socket access")
			return
		}
		if *body.DockerSocketEnabled {
			orch := orchestrator.Get()
			if orch == nil || orch.BackendName() != "docker" {
				writeError(w, http.StatusBadRequest, "Docker socket access requires the Docker backend")
				return
			}
		}
		if *body.DockerSocketEnabled != inst.DockerSocketEnabled {
			if err := database.DB.Model(&inst).Update("docker_socket_enabled", *body.DockerSocketEnabled).Error; err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to update Docker socket access")
				return
			}
			inst.DockerSocketEnabled = *body.DockerSocketEnabled
			socketChanged = true
		}
	}

	// Reassign team. Admins always allowed; non-admins must be a manager
	// of both the current team and the target team.
	if body.TeamID != nil && *body.TeamID > 0 && *body.TeamID != inst.TeamID {
		caller := middleware.GetUser(r)
		if caller == nil {
			writeError(w, http.StatusUnauthorized, "Authentication required")
			return
		}
		newTeamID := *body.TeamID
		if _, err := database.GetTeam(newTeamID); err != nil {
			writeError(w, http.StatusBadRequest, "Unknown team")
			return
		}
		if caller.Role != "admin" {
			if !database.IsTeamManager(caller.ID, inst.TeamID) || !database.IsTeamManager(caller.ID, newTeamID) {
				writeError(w, http.StatusForbidden, "You must be a manager of both the current and target teams to reassign")
				return
			}
		}
		if err := database.DB.Model(&inst).Update("team_id", newTeamID).Error; err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to reassign team")
			return
		}
		inst.TeamID = newTeamID
	}

	// Update search provider selection
	searchChanged := false
	if body.SearchProvider != nil {
		if !isValidSearchProvider(*body.SearchProvider) {
			writeError(w, http.StatusBadRequest, "search_provider must be \"\" or \"brave\"")
			return
		}
		if *body.SearchProvider != inst.SearchProvider {
			searchChanged = true
		}
		database.DB.Model(&inst).Update("search_provider", *body.SearchProvider)
		inst.SearchProvider = *body.SearchProvider
	}

	// Update agent type (validated against the static registry). Takes effect
	// on the next restart/image update — the running container is untouched.
	if body.AgentType != nil && *body.AgentType != "" {
		if err := agentshim.Validate(*body.AgentType); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if *body.AgentType != inst.EffectiveAgentType() {
			database.DB.Model(&inst).Update("agent_type", *body.AgentType)
			invalidateAgentCaches(inst.ID)
		}
	}

	// Update Brave API key
	if body.BraveAPIKey != nil {
		searchChanged = true
		if *body.BraveAPIKey != "" {
			encrypted, err := utils.Encrypt(*body.BraveAPIKey)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to encrypt API key")
				return
			}
			database.DB.Model(&inst).Update("brave_api_key", encrypted)
			inst.BraveAPIKey = encrypted
		} else {
			database.DB.Model(&inst).Update("brave_api_key", "")
			inst.BraveAPIKey = ""
		}
	}
	if searchChanged {
		// Two independent channels, both always needed:
		//   - BRAVE_API_KEY only reaches the container on (re)create, so
		//     reconcile it via the same drift-check restart path env-var edits
		//     use.
		//   - plugins.entries.brave.* / tools.web.search.provider live in the
		//     agent's own config and only ever arrive over SSH.
		// The push must therefore happen either way. Gating it on "no restart
		// was needed" is what made the feature look broken on a fresh setup:
		// the very first save is the one that adds BRAVE_API_KEY, so it always
		// restarted and never pushed, leaving the agent with the key but no
		// provider selected until the user happened to save a second time.
		// pushSearchConfig's SSH wait is sized to ride out that restart.
		if EnsureEnvPropagated(r.Context(), inst, callerID(r), "BRAVE_API_KEY") {
			log.Printf("instance %d: restarting to apply updated search provider env", inst.ID)
		}
		pushSearchConfig(inst.ID, inst.Name)
	}

	// Update default model
	if body.DefaultModel != nil {
		database.DB.Model(&inst).Update("default_model", *body.DefaultModel)
	}

	// Update timezone
	if body.Timezone != nil {
		database.DB.Model(&inst).Update("timezone", *body.Timezone)
	}

	// Update user agent
	if body.UserAgent != nil {
		database.DB.Model(&inst).Update("user_agent", *body.UserAgent)
	}

	// Update the virtual WebAuthn authenticator. Applied live to a running
	// browser (no restart needed); stored passkeys are kept when turned off.
	if body.VirtualAuthenticator != nil && *body.VirtualAuthenticator != inst.VirtualAuthenticator {
		if !browserauthn.ValidSetting(*body.VirtualAuthenticator) {
			writeError(w, http.StatusBadRequest, "Invalid virtual_authenticator (use \"\", platform, security_key or both)")
			return
		}
		database.DB.Model(&inst).Update("virtual_authenticator", *body.VirtualAuthenticator)
		inst.VirtualAuthenticator = *body.VirtualAuthenticator
		if BrowserAuthn != nil {
			instanceID := inst.ID
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := BrowserAuthn.Reload(ctx, instanceID); err != nil {
					log.Printf("virtual authenticator reload for instance %d: %v", instanceID, err)
				}
			}()
		}
	}

	// Update outbound proxy. Like env vars, it only reaches the container on
	// (re)create, so a real change triggers the auto-restart below.
	proxyChanged := false
	if body.ProxyMode != nil || body.ProxyURL != nil {
		before := outboundproxy.Effective(inst)
		updates := map[string]interface{}{}
		mode := inst.ProxyMode
		if body.ProxyMode != nil {
			if !outboundproxy.ValidMode(*body.ProxyMode) {
				writeError(w, http.StatusBadRequest, "Invalid proxy_mode (use inherit, custom or off)")
				return
			}
			mode = *body.ProxyMode
			updates["proxy_mode"] = mode
		}
		if body.ProxyURL != nil {
			enc, changed, err := outboundproxy.PrepareUpdate(*body.ProxyURL, inst.ProxyURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if changed {
				updates["proxy_url"] = enc
			}
		}
		storedURL := inst.ProxyURL
		if v, ok := updates["proxy_url"]; ok {
			storedURL = v.(string)
		}
		if mode == outboundproxy.ModeCustom && storedURL == "" {
			writeError(w, http.StatusBadRequest, "proxy_url is required when proxy_mode is custom")
			return
		}
		if len(updates) > 0 {
			if err := database.DB.Model(&inst).Updates(updates).Error; err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to save proxy settings")
				return
			}
			inst.ProxyMode, inst.ProxyURL = mode, storedURL
			proxyChanged = outboundproxy.Effective(inst) != before
		}
	}

	// Browser-pod settings (only meaningful for non-legacy instances).
	if body.BrowserProvider != nil {
		database.DB.Model(&inst).Update("browser_provider", *body.BrowserProvider)
	}
	if body.BrowserImage != nil {
		database.DB.Model(&inst).Update("browser_image", *body.BrowserImage)
	}
	if body.BrowserStorage != nil {
		database.DB.Model(&inst).Update("browser_storage", *body.BrowserStorage)
	}
	if body.BrowserIdleMinutes != nil {
		database.DB.Model(&inst).Update("browser_idle_minutes", body.BrowserIdleMinutes)
	}

	// Update allowed source IPs (admin only)
	if body.AllowedSourceIPs != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can configure source IP restrictions")
			return
		}
		// Validate the IP list before saving
		if *body.AllowedSourceIPs != "" {
			if _, err := sshproxy.ParseIPRestrictions(*body.AllowedSourceIPs); err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("Invalid source IP restriction: %v", err))
				return
			}
		}
		database.DB.Model(&inst).Update("allowed_source_ips", *body.AllowedSourceIPs)
	}

	// Update models config
	if body.Models != nil {
		if body.Models.Disabled == nil {
			body.Models.Disabled = []string{}
		}
		if body.Models.Extra == nil {
			body.Models.Extra = []string{}
		}
		b, _ := json.Marshal(body.Models)
		database.DB.Model(&inst).Update("models_config", string(b))
	}

	// Update enabled providers (admin only)
	if body.EnabledProviders != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can configure LLM gateway providers")
			return
		}
		b, _ := json.Marshal(*body.EnabledProviders)
		database.DB.Model(&inst).Update("enabled_providers", string(b))
		allIDs := allProviderIDsForInstance(inst.ID, *body.EnabledProviders)
		if err := internalproxy.EnsureKeysForInstance(inst.ID, allIDs); err != nil {
			log.Printf("Failed to ensure LLM gateway keys for instance %d: %s", inst.ID, utils.SanitizeForLog(err.Error()))
		}
	}

	// Update display name (admin only)
	if body.DisplayName != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can rename instances")
			return
		}
		trimmed := strings.TrimSpace(*body.DisplayName)
		if trimmed == "" {
			writeError(w, http.StatusBadRequest, "Display name cannot be empty")
			return
		}
		database.DB.Model(&inst).Update("display_name", trimmed)
	}

	// Update CPU/memory resources (admin only)
	resourcesChanged := false
	if body.CPURequest != nil || body.CPULimit != nil || body.MemoryRequest != nil || body.MemoryLimit != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can change resource limits")
			return
		}

		cpuReq := inst.CPURequest
		cpuLim := inst.CPULimit
		memReq := inst.MemoryRequest
		memLim := inst.MemoryLimit

		if body.CPURequest != nil {
			cpuReq = *body.CPURequest
		}
		if body.CPULimit != nil {
			cpuLim = *body.CPULimit
		}
		if body.MemoryRequest != nil {
			memReq = *body.MemoryRequest
		}
		if body.MemoryLimit != nil {
			memLim = *body.MemoryLimit
		}

		if err := ValidateResourceQuantities(ResourceQuantities{
			CPURequest:    cpuReq,
			CPULimit:      cpuLim,
			MemoryRequest: memReq,
			MemoryLimit:   memLim,
		}); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		database.DB.Model(&inst).Updates(map[string]interface{}{
			"cpu_request":    cpuReq,
			"cpu_limit":      cpuLim,
			"memory_request": memReq,
			"memory_limit":   memLim,
		})
		resourcesChanged = true
	}

	// Update VNC resolution (admin only)
	if body.VNCResolution != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can change VNC resolution")
			return
		}
		if *body.VNCResolution != "" && !resolutionRegex.MatchString(*body.VNCResolution) {
			writeError(w, http.StatusBadRequest, "Invalid resolution format (e.g., 1920x1080)")
			return
		}
		database.DB.Model(&inst).Update("vnc_resolution", *body.VNCResolution)
	}

	// Update env vars (PATCH-style: set+unset). Only write and restart when the
	// plaintext set actually changed — a no-op request (e.g. the user clicked
	// Save without modifying anything) skips both.
	envVarsChanged := false
	if len(body.EnvVarsSet) > 0 || len(body.EnvVarsUnset) > 0 {
		updated, changed, err := ApplyEnvVarsDelta(inst.EnvVars, body.EnvVarsSet, body.EnvVarsUnset)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if changed {
			if err := database.DB.Model(&inst).Update("env_vars", updated).Error; err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to save env vars")
				return
			}
			envVarsChanged = true
			localCount := len(decodeEncryptedEnvVarsJSON(updated))
			globalRaw, _ := database.GetSetting("default_env_vars")
			analytics.Track(r.Context(), analytics.EventInstanceEnvVarsEdited, map[string]any{
				"instance_id":     inst.ID,
				"local_env_vars":  localCount,
				"global_env_vars": len(decodeEncryptedEnvVarsJSON(globalRaw)),
			})
		}
	}

	// Update pod placement / service account / port config (admin only)
	placementChanged := false
	if body.PodAnnotations != nil || body.NodeSelector != nil || body.Tolerations != nil || body.Affinity != nil ||
		body.ServiceAccountAnnotations != nil || body.Ports != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can change pod placement, service account, or port config")
			return
		}
		if body.PodAnnotations != nil {
			b, _ := json.Marshal(*body.PodAnnotations)
			database.DB.Model(&inst).Update("pod_annotations", string(b))
			placementChanged = true
		}
		if body.NodeSelector != nil {
			b, _ := json.Marshal(*body.NodeSelector)
			database.DB.Model(&inst).Update("node_selector", string(b))
			placementChanged = true
		}
		if body.Tolerations != nil {
			b, _ := json.Marshal(*body.Tolerations)
			database.DB.Model(&inst).Update("tolerations", string(b))
			placementChanged = true
		}
		if body.Affinity != nil {
			if *body.Affinity != "" {
				var check interface{}
				if err := json.Unmarshal([]byte(*body.Affinity), &check); err != nil {
					writeError(w, http.StatusBadRequest, "Invalid affinity JSON")
					return
				}
			}
			database.DB.Model(&inst).Update("affinity", *body.Affinity)
			placementChanged = true
		}
		if body.ServiceAccountAnnotations != nil {
			b, _ := json.Marshal(*body.ServiceAccountAnnotations)
			database.DB.Model(&inst).Update("service_account_annotations", string(b))
			placementChanged = true
		}
		if body.Ports != nil {
			b, _ := json.Marshal(*body.Ports)
			database.DB.Model(&inst).Update("ports", string(b))
			placementChanged = true
		}
	}

	// Update OpenBao secret grants (admin only, matching EnabledProviders'
	// posture: this widens/narrows what secrets an agent can read/write, a
	// privileged decision). Rewriting the instance's OpenBao policy takes
	// effect immediately server-side -- no container restart needed, since
	// the token itself never changes on a pure grant edit (see
	// applyInstanceOpenbaoPolicy's doc comment).
	if body.SecretGrants != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can configure secret grants")
			return
		}
		grants := *body.SecretGrants
		for _, g := range grants {
			if g.Capability != "read" && g.Capability != "write" {
				writeError(w, http.StatusBadRequest, "secret grant capability must be \"read\" or \"write\"")
				return
			}
		}
		encoded := database.EncodeSecretGrants(grants)
		database.DB.Model(&inst).Update("secret_grants", encoded)
		inst.SecretGrants = encoded
		if err := applyInstanceOpenbaoPolicy(r.Context(), &inst); err != nil {
			log.Printf("instance %d: apply openbao policy failed: %v", inst.ID, err)
		}
	}

	// Update OpenConnector opt-ins (admin only, matching SecretGrants'
	// posture -- ConnectorAdminAccessEnabled in particular hands the agent
	// the shared connector's own admin bearer token, a materially bigger
	// grant than a scoped runtime token). Toggling either needs an env-var
	// drift check (OOMOL_CONNECT_* only reaches the container on
	// (re)create); toggling ConnectorMCPEnabled additionally needs an SSH
	// push/unset of mcp.servers.open-connector, since that lives in the
	// agent's own OpenClaw config, not the container env.
	connectorEnvChanged := false
	connectorMCPChanged := false
	if body.ConnectorMCPEnabled != nil || body.ConnectorAdminAccessEnabled != nil {
		user := middleware.GetUser(r)
		if user == nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "Only admins can configure OpenConnector access")
			return
		}
	}
	if body.ConnectorMCPEnabled != nil && *body.ConnectorMCPEnabled != inst.ConnectorMCPEnabled {
		database.DB.Model(&inst).Update("connector_mcp_enabled", *body.ConnectorMCPEnabled)
		inst.ConnectorMCPEnabled = *body.ConnectorMCPEnabled
		connectorEnvChanged = true
		connectorMCPChanged = true
	}
	if body.ConnectorAdminAccessEnabled != nil && *body.ConnectorAdminAccessEnabled != inst.ConnectorAdminAccessEnabled {
		database.DB.Model(&inst).Update("connector_admin_access_enabled", *body.ConnectorAdminAccessEnabled)
		inst.ConnectorAdminAccessEnabled = *body.ConnectorAdminAccessEnabled
		connectorEnvChanged = true
	}
	if connectorEnvChanged {
		// Mint (opted in) or revoke (opted out) the runtime token to match
		// the new ConnectorMCPEnabled state before checking env drift, so the
		// drift check sees the token this save is supposed to produce.
		ensureInstanceConnectorToken(r.Context(), &inst)
		if EnsureEnvPropagated(r.Context(), inst, callerID(r),
			"OOMOL_CONNECT_RUNTIME_TOKEN", "OPEN_CONNECTOR_BASE_URL", "OOMOL_CONNECT_ADMIN_TOKEN") {
			log.Printf("instance %d: restarting to apply updated OpenConnector env", inst.ID)
		}
	}
	if connectorMCPChanged {
		pushConnectorMCPConfig(inst.ID, inst.Name)
	}

	// Re-fetch
	database.DB.First(&inst, inst.ID)

	// Push updated config to the running instance
	orch := orchestrator.Get()
	orchStatus := "stopped"
	if orch != nil {
		orchStatus, _ = orch.GetInstanceStatus(r.Context(), inst.Name)
	}

	// Apply resource changes to running container
	if resourcesChanged && orch != nil && orchStatus == "running" {
		if err := orch.UpdateResources(r.Context(), inst.Name, orchestrator.UpdateResourcesParams{
			CPURequest:    inst.CPURequest,
			CPULimit:      inst.CPULimit,
			MemoryRequest: inst.MemoryRequest,
			MemoryLimit:   inst.MemoryLimit,
		}); err != nil {
			log.Printf("Failed to update resources for instance %d: %v", inst.ID, err)
		}
		// On Kubernetes this mutates .spec.template, so the Deployment
		// controller replaces the pod and the SSH host key changes with it.
		// Docker updates resources in place, where this is a harmless re-pin
		// of the same key on the next handshake.
		clearInstanceHostKey(inst.ID, "resource update")
	}

	// Apply placement changes to running deployment. Any field here (pod
	// annotations, node selector, tolerations, affinity, service account,
	// ports) touches .spec.template, so the Deployment controller recreates
	// the pod automatically (Recreate strategy) - but the control plane's
	// existing SSH connection/tunnels still point at the old pod and won't
	// notice on their own. Tear them down first, same as a manual restart
	// does, so the WaitForSSH below reconnects to the new pod instead of
	// hanging on the dead one.
	if placementChanged && orch != nil && orchStatus == "running" {
		if SSHMgr != nil {
			SSHMgr.CancelReconnection(inst.ID)
		}
		if TunnelMgr != nil {
			if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
				log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
			}
		}
		placement := instancePlacementParams(inst)
		if err := orch.UpdatePlacementConfig(r.Context(), inst.Name, orchestrator.UpdatePlacementParams{
			PodAnnotations:            placement.PodAnnotations,
			NodeSelector:              placement.NodeSelector,
			Tolerations:               placement.Tolerations,
			Affinity:                  inst.Affinity,
			ServiceAccountAnnotations: placement.ServiceAccountAnnotations,
			Ports:                     placement.Ports,
		}); err != nil {
			log.Printf("Failed to update placement config for instance %d: %v", inst.ID, err)
		}
		// The recreated pod comes up with a new SSH host key, so the pin has to
		// go with the torn-down connection above -- otherwise the WaitForSSH
		// below reconnects into a host key mismatch instead of the new pod.
		clearInstanceHostKey(inst.ID, "placement update")
	}

	if orch != nil && orchStatus == "running" {
		models := resolveInstanceModels(inst)
		gatewayProviders := resolveLLMProviders(inst)
		instID := inst.ID
		instName := inst.Name
		go func() {
			bgCtx := context.Background()
			if _, err := SSHMgr.WaitForSSH(bgCtx, instID, 30*time.Second); err != nil {
				log.Printf("Failed to get SSH connection for instance %d during configure: %v", instID, err)
				return
			}
			ConfigureInstance(bgCtx, orch, instID, instName, models, gatewayProviders, config.Cfg.InternalProxyPort)
			deployActiveConnectionSkills(instID)
		}()
	}

	status := resolveStatus(&inst, orchStatus)
	// Auto-restart so the new env vars are injected into the container.
	// EnsureEnvPropagated re-derives the desired env from inst (GORM wrote the
	// new env_vars back onto the struct above) and compares it against what
	// the container actually has, so this also recovers an earlier save that
	// never made it in -- re-saving the same value reports changed=false and
	// would otherwise be a permanent no-op. Unset keys are passed as touched
	// names because a removal leaves no trace in the desired map.
	restarting := false
	if envVarsChanged {
		touched := make([]string, 0, len(body.EnvVarsSet)+len(body.EnvVarsUnset))
		for name := range body.EnvVarsSet {
			touched = append(touched, name)
		}
		touched = append(touched, body.EnvVarsUnset...)
		if EnsureEnvPropagated(r.Context(), inst, callerID(r), touched...) {
			restarting = true
			status = "restarting"
		}
	}
	if proxyChanged && !restarting && status == "running" {
		restartInstanceAsync(inst, callerID(r))
		restarting = true
		status = "restarting"
	}
	if proxyChanged {
		// A running browser pod keeps its spawn-time env; recycle it so the
		// next open picks up the new proxy.
		stopBrowserSessionAsync(inst.ID)
	}

	resp := instanceToResponse(inst, status)
	if socketChanged || ((envVarsChanged || proxyChanged) && (restarting || status == "running")) {
		resp.RequiresRestart = true
	}
	resp.Restarting = restarting
	if orch != nil {
		if info, err := orch.GetInstanceImageInfo(r.Context(), inst.Name); err == nil && info != "" {
			resp.LiveImageInfo = &info
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func GetInstanceStats(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	orch := orchestrator.Get()
	if orch == nil {
		WriteOrchestratorUnavailable(w)
		return
	}

	stats, err := orch.GetContainerStats(r.Context(), inst.Name)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Stats unavailable")
		return
	}

	writeJSON(w, http.StatusOK, stats)
}

func UpdateInstanceImage(w http.ResponseWriter, r *http.Request) {
	user := middleware.GetUser(r)
	if user == nil || user.Role != "admin" {
		writeError(w, http.StatusForbidden, "Only admins can update instance images")
		return
	}

	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	orch := orchestrator.Get()
	if orch == nil {
		WriteOrchestratorUnavailable(w)
		return
	}

	orchStatus, _ := orch.GetInstanceStatus(r.Context(), inst.Name)
	if orchStatus != "running" {
		writeError(w, http.StatusBadRequest, "Instance must be running to update image")
		return
	}

	effectiveImage := getEffectiveImage(inst)
	if effectiveImage == "" {
		writeError(w, http.StatusBadRequest, "No container image configured")
		return
	}
	if strings.Contains(effectiveImage, "@sha256:") {
		writeError(w, http.StatusBadRequest, "Cannot update a digest-pinned image; use a tag-based image instead")
		return
	}

	// Set status to restarting
	database.DB.Model(&inst).Updates(map[string]interface{}{
		"status":     "restarting",
		"updated_at": time.Now().UTC(),
	})

	// Stop SSH tunnels before update; they will be recreated by the background manager
	if SSHMgr != nil {
		SSHMgr.CancelReconnection(inst.ID)
	}
	if TunnelMgr != nil {
		if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
			log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
		}
	}

	instID := inst.ID
	instName := inst.Name
	startInstanceTask(taskmanager.TaskInstanceImageUpdate, inst.ID, callerID(r), inst.DisplayName,
		fmt.Sprintf("Updating image for %s", inst.DisplayName),
		func(ctx context.Context) {
			// UpdateImage replaces the whole pod spec (see RestartInstance),
			// so it must be built from the exact same source of truth as a
			// normal restart (buildCreateParams) rather than a hand-rolled
			// subset of fields - a hand-rolled EnvVars map here previously
			// silently dropped global/instance env var overrides and the
			// OPENCLAW_INITIAL_SLACK/DISCORD vars on every image update.
			params := buildCreateParams(inst)
			err := orch.UpdateImage(ctx, instName, params)
			// UpdateImage replaces the container, giving it a fresh SSH host
			// key. Clear the pin unconditionally: on the failure path the pod
			// may still have been replaced (the branch below explicitly handles
			// it still running), and a stale pin would block every reconnect.
			clearInstanceHostKey(instID, "image update")
			if err != nil {
				log.Printf("Failed to update image for instance %d: %v", instID, err)
				finalStatus := "error"
				if liveStatus, lerr := orch.GetInstanceStatus(ctx, instName); lerr == nil && liveStatus == "running" {
					log.Printf("Instance %d pod is still running after UpdateImage failure; keeping status=running so tunnels are reconciled", instID)
					finalStatus = "running"
				}
				database.DB.Model(&database.Instance{}).Where("id = ?", instID).Updates(map[string]interface{}{
					"status":         finalStatus,
					"status_message": fmt.Sprintf("Image update failed: %v", err),
					"updated_at":     time.Now().UTC(),
				})
				return
			}
			log.Printf("Image updated successfully for instance %d", instID)
			invalidateAgentCaches(instID)
			database.DB.Model(&database.Instance{}).Where("id = ?", instID).Updates(map[string]interface{}{
				"status":     "running",
				"updated_at": time.Now().UTC(),
			})
		})

	writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting"})
}

func DeleteInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	// Stop SSH tunnels and close connection before deleting
	if SSHMgr != nil {
		SSHMgr.CancelReconnection(inst.ID)
	}
	if TunnelMgr != nil {
		if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
			log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
		}
	}

	// Revoke this instance's scoped OpenConnector runtime token, if any, so
	// the connector's token list doesn't accumulate orphans. Best-effort and
	// synchronous (a single admin-API DELETE) — cheap enough not to bother
	// backgrounding, and doing it before the DB row is gone keeps
	// ConnectorTokenID available without a re-read.
	revokeInstanceConnectorToken(r.Context(), inst)

	if orch := orchestrator.Get(); orch != nil {
		// Cancel any in-flight browser spawn first so it can't recreate the pod
		// we're about to delete (and so its toast stops spinning).
		cancelActiveBrowserSpawn(inst.ID)
		// Tear down the on-demand browser pod first so its container/volume
		// don't outlive the agent. Best-effort: a failure here shouldn't
		// block the agent cleanup or DB delete.
		// Stop the authenticator manager while the browser is still reachable
		// so its final reconcile doesn't wait on a pod that's being deleted.
		if BrowserAuthn != nil {
			BrowserAuthn.Stop(inst.ID)
		}
		if BrowserAdmin != nil {
			if err := BrowserAdmin.DeleteBrowserPod(r.Context(), inst.ID); err != nil {
				log.Printf("Failed to delete browser pod for %s: %v", utils.SanitizeForLog(inst.Name), err)
			}
		}
		if err := orch.DeleteInstance(r.Context(), inst.Name); err != nil {
			log.Printf("Failed to delete container resources for %s – proceeding with DB cleanup: %v", utils.SanitizeForLog(inst.Name), err)
		}
	}
	if err := database.DeleteBrowserSession(inst.ID); err != nil {
		log.Printf("Failed to delete browser session row for %s: %v", utils.SanitizeForLog(inst.Name), err)
	}
	if BrowserAuthn != nil {
		BrowserAuthn.Stop(inst.ID) // no-op if already stopped above
	}
	if err := database.DeleteBrowserPasskeysForInstance(inst.ID); err != nil {
		log.Printf("Failed to delete browser passkeys for %s: %v", utils.SanitizeForLog(inst.Name), err)
	}

	// Delete instance-specific providers (API key is on the provider row)
	database.DB.Where("instance_id = ?", inst.ID).Delete(&database.LLMProvider{})

	// Delete associated gateway keys
	database.DB.Where("instance_id = ?", inst.ID).Delete(&database.LLMProxyKey{})

	// Best-effort: remove the instance's Composio connected accounts upstream,
	// then drop the local connection rows.
	if client, ok := composioClient(); ok {
		var conns []database.ComposioConnection
		database.DB.Where("instance_id = ?", inst.ID).Find(&conns)
		for _, c := range conns {
			if c.ComposioConnectedAccountID != "" {
				if err := client.DeleteConnectedAccount(r.Context(), c.ComposioConnectedAccountID); err != nil {
					log.Printf("Failed to delete Composio connected account %s for instance %d: %v", c.ComposioConnectedAccountID, inst.ID, err)
				}
			}
		}
	}
	database.DB.Where("instance_id = ?", inst.ID).Delete(&database.ComposioConnection{})

	database.DB.Delete(&inst)
	invalidateAgentCaches(inst.ID)
	var remaining int64
	database.DB.Model(&database.Instance{}).Count(&remaining)
	analytics.Track(r.Context(), analytics.EventInstanceDeleted, map[string]any{
		"remaining_instances": remaining,
	})
	w.WriteHeader(http.StatusNoContent)
}

func StartInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanMutateInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Only admins or team managers can start instances")
		return
	}

	if orch := orchestrator.Get(); orch != nil {
		// Rebuild the spec from the database instead of just scaling the
		// existing workload back up. Env vars are only ever injected when a
		// spec is built, so a bare start resurrects the container with
		// whatever env it had when it was stopped and silently ignores
		// anything saved while it was down. RestartInstance is the same call
		// the manual restart button makes; on both backends it is safe
		// against an already-stopped workload.
		if err := orch.RestartInstance(r.Context(), inst.Name, buildCreateParams(inst)); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to start instance: %v", err))
			return
		}
	}

	database.DB.Model(&inst).Updates(map[string]interface{}{
		"status":     "running",
		"updated_at": time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

func StopInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanMutateInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Only admins or team managers can stop instances")
		return
	}

	// Stop SSH tunnels and close connection for this instance
	if SSHMgr != nil {
		SSHMgr.CancelReconnection(inst.ID)
	}
	if TunnelMgr != nil {
		if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
			log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
		}
	}

	if orch := orchestrator.Get(); orch != nil {
		if err := orch.StopInstance(r.Context(), inst.Name); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to stop instance: %v", err))
			return
		}
	}

	database.DB.Model(&inst).Updates(map[string]interface{}{
		"status":     "stopping",
		"updated_at": time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
}

func RestartInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanMutateInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Only admins or team managers can restart instances")
		return
	}

	// Stop SSH tunnels and close connection before restart; they will be recreated by the background manager
	if SSHMgr != nil {
		SSHMgr.CancelReconnection(inst.ID)
	}
	if TunnelMgr != nil {
		if err := TunnelMgr.StopTunnelsForInstance(inst.ID); err != nil {
			log.Printf("Failed to stop tunnels for instance %d: %v", inst.ID, err)
		}
	}

	if orch := orchestrator.Get(); orch != nil {
		// buildCreateParams is the single source of truth for CreateParams —
		// it merges global + per-instance user env vars before applying the
		// reserved system vars. Duplicating the param struct inline here used
		// to drop user env vars on every manual restart.
		params := buildCreateParams(inst)

		if err := orch.RestartInstance(r.Context(), inst.Name, params); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to restart instance: %v", err))
			return
		}
		clearInstanceHostKey(inst.ID, "restart")
		invalidateAgentCaches(inst.ID)
	}

	database.DB.Model(&inst).Updates(map[string]interface{}{
		"status":     "restarting",
		"updated_at": time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "restarting"})
}

func GetInstanceConfig(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	orch := orchestrator.Get()
	if orch == nil {
		WriteOrchestratorUnavailable(w)
		return
	}

	if SSHMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "SSH manager not initialized")
		return
	}

	client, err := agentshim.DefaultFactory().ForInstance(r.Context(), inst.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to resolve agent client: %v", err))
		return
	}

	content, language, err := client.GetConfig(r.Context(), "")
	if err != nil {
		var te *agentshim.TransportError
		if errors.As(err, &te) {
			log.Printf("Failed to get SSH connection for instance %d: %v", inst.ID, err)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("SSH connection failed: %v", te.Err))
			return
		}
		writeError(w, http.StatusServiceUnavailable, "Instance must be running to read config")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"config": content, "language": language})
}

func UpdateInstanceConfig(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var body struct {
		Config string `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	var inst database.Instance
	if err := database.DB.First(&inst, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	if !middleware.CanAccessInstance(r, inst.ID) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	if SSHMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "SSH manager not initialized")
		return
	}

	orch := orchestrator.Get()
	if orch == nil {
		WriteOrchestratorUnavailable(w)
		return
	}

	client, err := agentshim.DefaultFactory().ForInstance(r.Context(), inst.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to resolve agent client: %v", err))
		return
	}

	// The config file's declared language (meta config_files) decides what
	// can be validated server-side; config-set itself passes bytes through
	// unchanged, so a YAML (Hermes) or plaintext file must not be JSON-checked.
	var file *agentshim.ConfigFile
	if caps, capErr := client.Capabilities(r.Context()); capErr == nil {
		file = caps.FindConfigFile("")
	}
	language := ""
	if file != nil {
		language = file.Language
	}
	if language == "json" && !json.Valid([]byte(body.Config)) {
		writeError(w, http.StatusBadRequest, "Invalid JSON in config")
		return
	}

	if err := client.SetConfig(r.Context(), "", body.Config); err != nil {
		var te *agentshim.TransportError
		if errors.As(err, &te) {
			log.Printf("Failed to get SSH connection for instance %d: %v", inst.ID, err)
			writeError(w, http.StatusBadGateway, fmt.Sprintf("SSH connection failed: %v", te.Err))
			return
		}
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to write config: %v", err))
		return
	}

	// Restart the agent when the config file declares it (best-effort,
	// matching historical behavior).
	restarted := false
	if file != nil && file.RestartRequired {
		if rerr := client.Restart(r.Context()); rerr != nil {
			log.Printf("Failed to restart agent for instance %d: %v", inst.ID, rerr)
		}
		restarted = true
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"config":    body.Config,
		"restarted": restarted,
		"language":  language,
	})
}

func CloneInstance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}

	var src database.Instance
	if err := database.DB.First(&src, id).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}

	// Generate clone display name and K8s-safe name
	cloneDisplayName := src.DisplayName + " (Copy)"
	cloneName := generateName(cloneDisplayName)

	// Ensure name uniqueness
	var count int64
	database.DB.Model(&database.Instance{}).Where("name = ?", cloneName).Count(&count)
	if count > 0 {
		suffix := hex.EncodeToString(func() []byte { b := make([]byte, 3); rand.Read(b); return b }())
		cloneName = cloneName + "-" + suffix
		if len(cloneName) > 63 {
			cloneName = cloneName[:63]
		}
	}

	// Generate new gateway token
	gatewayTokenPlain := generateToken()
	encGatewayToken, err := utils.Encrypt(gatewayTokenPlain)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to encrypt gateway token")
		return
	}

	// Compute next sort_order
	var maxSortOrder int
	database.DB.Model(&database.Instance{}).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxSortOrder)

	// Do not inherit Docker socket access: a clone requires its own admin opt-in.
	inst := database.Instance{
		Name:            cloneName,
		DisplayName:     cloneDisplayName,
		AgentType:       src.AgentType,
		Status:          "creating",
		CPURequest:      src.CPURequest,
		CPULimit:        src.CPULimit,
		MemoryRequest:   src.MemoryRequest,
		MemoryLimit:     src.MemoryLimit,
		StorageHomebrew: src.StorageHomebrew,
		StorageHome:     src.StorageHome,
		BraveAPIKey:     src.BraveAPIKey,
		SearchProvider:  src.SearchProvider,
		ContainerImage:  src.ContainerImage,
		VNCResolution:   src.VNCResolution,
		Timezone:        src.Timezone,
		UserAgent:       src.UserAgent,
		ProxyMode:       src.ProxyMode,
		ProxyURL:        src.ProxyURL,
		GatewayToken:    encGatewayToken,
		ModelsConfig:    src.ModelsConfig,
		DefaultModel:    src.DefaultModel,
		SortOrder:       maxSortOrder + 1,
		// Carry over on-demand browser config so the clone behaves like the
		// original (same image override, idle timeout, storage size, and
		// pane-visibility default).
		BrowserProvider:    src.BrowserProvider,
		BrowserImage:       src.BrowserImage,
		BrowserIdleMinutes: src.BrowserIdleMinutes,
		BrowserStorage:     src.BrowserStorage,
		BrowserActive:      src.BrowserActive,
		BrowserEnabled:     src.BrowserEnabled,
		// Carry over the memory settings override so the clone searches the
		// same way the original does.
		MemorySettings: src.MemorySettings,
		// Carry over the context-engine override so the clone assembles/compacts
		// context the same way the original does.
		ContextEngine:         src.ContextEngine,
		ContextEngineSettings: src.ContextEngineSettings,
		SessionResetSettings:  src.SessionResetSettings,
		// The clone gets a copy of the browser profile, so it also gets the
		// virtual authenticator and its passkeys (copied after Create).
		VirtualAuthenticator: src.VirtualAuthenticator,
		// Carry over placement/service config so the clone schedules and is
		// reachable the same way the original is.
		PodAnnotations:            src.PodAnnotations,
		NodeSelector:              src.NodeSelector,
		Tolerations:               src.Tolerations,
		Affinity:                  src.Affinity,
		ServiceAccountAnnotations: src.ServiceAccountAnnotations,
		Ports:                     src.Ports,
	}

	if err := database.DB.Create(&inst).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create cloned instance")
		return
	}
	// GORM's `default:true` on BrowserActive overrides the explicit `false`
	// passed in via Create (false is the Go zero value, so the column is
	// omitted from the INSERT and the DB-level default kicks in). Patch it
	// after Create so a clone of a pane-hidden instance stays pane-hidden.
	if !src.BrowserActive {
		database.DB.Model(&inst).Update("browser_active", false)
		inst.BrowserActive = false
	}
	if err := database.CloneBrowserPasskeys(src.ID, inst.ID); err != nil {
		log.Printf("clone: copy browser passkeys to %s: %v", utils.SanitizeForLog(inst.Name), err)
	}

	// Inherit shared folder memberships from the source so the clone mounts
	// the same shared volumes. Best-effort: log and continue on failure rather
	// than aborting the clone.
	if folders, ferr := database.GetSharedFoldersForInstance(src.ID); ferr != nil {
		log.Printf("clone %d: read source shared folders: %v", inst.ID, ferr)
	} else {
		for _, sf := range folders {
			ids := append(database.ParseSharedFolderInstanceIDs(sf.InstanceIDs), inst.ID)
			if uerr := database.UpdateSharedFolder(sf.ID, map[string]interface{}{
				"instance_ids": database.EncodeSharedFolderInstanceIDs(ids),
			}); uerr != nil {
				log.Printf("clone %d: attach shared folder %d: %v", inst.ID, sf.ID, uerr)
			}
		}
	}

	// Run the full clone operation asynchronously. The task is cancellable:
	// hitting POST /api/v1/tasks/{id}/cancel cancels the Run context (so
	// in-flight orchestrator calls abort) and then runs the OnCancel
	// callback, which tears down whatever was created and removes the DB
	// row. Cleanup is idempotent and best-effort.
	startInstanceTaskFull(taskmanager.TaskInstanceClone, inst.ID, callerID(r), inst.DisplayName,
		"Cloning instance",
		fmt.Sprintf("Cloning %s to %s", src.DisplayName, inst.DisplayName),
		cloneOnCancel(inst.ID, cloneName),
		func(ctx context.Context) {
			orch := orchestrator.Get()
			if orch == nil {
				setStatusMessage(inst.ID, "Failed: no orchestrator available")
				database.DB.Model(&inst).Update("status", "error")
				return
			}

			effectiveImage := getEffectiveImage(inst)
			effectiveResolution := getEffectiveResolution(inst)
			effectiveTimezone := getEffectiveTimezone(inst)
			effectiveUserAgent := getEffectiveUserAgent(inst)

			envVars := buildCreateParams(inst).EnvVars
			applyReservedAgentEnv(envVars, inst, gatewayTokenPlain)

			placement := instancePlacementParams(inst)

			// Create container/deployment with empty volumes
			err := orch.CreateInstance(ctx, orchestrator.CreateParams{
				Name:                      cloneName,
				CPURequest:                inst.CPURequest,
				CPULimit:                  inst.CPULimit,
				MemoryRequest:             inst.MemoryRequest,
				MemoryLimit:               inst.MemoryLimit,
				StorageHomebrew:           inst.StorageHomebrew,
				StorageHome:               inst.StorageHome,
				ContainerImage:            effectiveImage,
				VNCResolution:             effectiveResolution,
				Timezone:                  effectiveTimezone,
				UserAgent:                 effectiveUserAgent,
				EnvVars:                   envVars,
				PodAnnotations:            placement.PodAnnotations,
				NodeSelector:              placement.NodeSelector,
				Tolerations:               placement.Tolerations,
				Affinity:                  inst.Affinity,
				ServiceAccountAnnotations: placement.ServiceAccountAnnotations,
				Ports:                     placement.Ports,
				OnProgress:                func(msg string) { setStatusMessage(inst.ID, msg) },
				SharedFolderMounts:        getSharedFolderMounts(inst.ID),
			})
			if err != nil {
				log.Printf("Failed to create container for clone %s: %v", cloneName, err)
				setStatusMessage(inst.ID, fmt.Sprintf("Failed: %v", err))
				database.DB.Model(&inst).Update("status", "error")
				return
			}

			// Clone volume data from source
			setStatusMessage(inst.ID, "Cloning volumes...")
			if err := orch.CloneVolumes(ctx, src.Name, cloneName); err != nil {
				log.Printf("Failed to clone volumes from %s to %s: %v", src.Name, cloneName, err)
				// Continue anyway – instance is created, just without cloned data
			}
			// Clone the on-demand browser profile volume too, so Chrome cookies,
			// sessions, and persisted state follow the clone. Best-effort: if the
			// source never launched a browser there's nothing to copy.
			if BrowserAdmin != nil {
				if err := BrowserAdmin.CloneBrowserVolume(ctx, src.Name, cloneName); err != nil {
					log.Printf("Failed to clone browser volume from %s to %s: %v", src.Name, cloneName, err)
				}
			}

			clearStatusMessage(inst.ID)
			database.DB.Model(&inst).Updates(map[string]interface{}{
				"status":     "running",
				"updated_at": time.Now().UTC(),
			})

			// Push models and API keys to the running instance
			// Re-fetch to get latest state
			database.DB.First(&inst, inst.ID)
			// Don't carry over gateway keys from source — the clone gets its own instance ID
			models := resolveInstanceModels(inst)
			if _, err := SSHMgr.WaitForSSH(ctx, inst.ID, 120*time.Second); err != nil {
				log.Printf("Failed to get SSH connection for clone %d during configure: %v", inst.ID, err)
				return
			}
			ConfigureInstance(ctx, orch, inst.ID, cloneName, models, nil, config.Cfg.InternalProxyPort)
		})

	writeJSON(w, http.StatusCreated, instanceToResponse(inst, "creating"))
}

// cloneOnCancel returns the cleanup callback for a clone task. It tears
// down whatever the in-flight Run may have created on the destination —
// container, volumes, browser pod, browser volume — and removes the
// destination DB row. Idempotent and best-effort: each step logs and
// continues so a partial failure can't trap the cleanup.
//
// IMPORTANT: this only touches the *destination*, never the source. The
// instanceID and cloneName captured in the closure are the destination's.
func cloneOnCancel(instanceID uint, cloneName string) taskmanager.OnCancel {
	return func(ctx context.Context) {
		setStatusMessage(instanceID, "Canceling clone...")
		if SSHMgr != nil {
			SSHMgr.CancelReconnection(instanceID)
		}
		if TunnelMgr != nil {
			if err := TunnelMgr.StopTunnelsForInstance(instanceID); err != nil {
				log.Printf("clone-cancel: stop tunnels for %d: %v", instanceID, err)
			}
		}
		// Cancel any in-flight browser spawn for the destination so it can't
		// recreate the pod we're about to delete.
		cancelActiveBrowserSpawn(instanceID)
		if BrowserAdmin != nil {
			if err := BrowserAdmin.DeleteBrowserPod(ctx, instanceID); err != nil {
				log.Printf("clone-cancel: delete browser pod for %s: %v", utils.SanitizeForLog(cloneName), err)
			}
		}
		if orch := orchestrator.Get(); orch != nil {
			if err := orch.DeleteInstance(ctx, cloneName); err != nil {
				log.Printf("clone-cancel: delete container for %s: %v", utils.SanitizeForLog(cloneName), err)
			}
		}
		if err := database.DeleteBrowserSession(instanceID); err != nil {
			log.Printf("clone-cancel: delete browser session row for %d: %v", instanceID, err)
		}
		if err := database.DeleteBrowserPasskeysForInstance(instanceID); err != nil {
			log.Printf("clone-cancel: delete browser passkeys for %d: %v", instanceID, err)
		}
		// Drop instance providers / gateway keys / instance row. Mirrors the
		// teardown in DeleteInstance so a canceled clone leaves no rows behind.
		database.DB.Where("instance_id = ?", instanceID).Delete(&database.LLMProvider{})
		database.DB.Where("instance_id = ?", instanceID).Delete(&database.LLMProxyKey{})
		// Detach the cancelled clone from any shared folders it inherited so
		// no dangling reference is left behind after the row is deleted.
		if folders, ferr := database.GetSharedFoldersForInstance(instanceID); ferr == nil {
			for _, sf := range folders {
				kept := make([]uint, 0)
				for _, id := range database.ParseSharedFolderInstanceIDs(sf.InstanceIDs) {
					if id != instanceID {
						kept = append(kept, id)
					}
				}
				if uerr := database.UpdateSharedFolder(sf.ID, map[string]interface{}{
					"instance_ids": database.EncodeSharedFolderInstanceIDs(kept),
				}); uerr != nil {
					log.Printf("clone-cancel: detach shared folder %d from %d: %v", sf.ID, instanceID, uerr)
				}
			}
		}
		database.DB.Delete(&database.Instance{}, instanceID)
		clearStatusMessage(instanceID)
	}
}

// SetBrowserActive flips the per-instance "show browser pane" toggle. Stopping
// the browser pod when the user hides the pane is intentionally NOT done here
// — the dedicated /browser/stop handler covers that and lets the frontend
// surface task feedback.
func SetBrowserActive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}
	if !middleware.CanAccessInstance(r, uint(id)) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}

	var body struct {
		BrowserActive *bool `json:"browser_active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.BrowserActive == nil {
		writeError(w, http.StatusBadRequest, "browser_active is required")
		return
	}

	if err := database.DB.Model(&database.Instance{}).
		Where("id = ?", id).
		Update("browser_active", *body.BrowserActive).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update instance")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"browser_active": *body.BrowserActive})
}

// SetBrowserEnabled is retained only to give old clients an explicit error.
// The upstream on-demand browser has no per-instance hard gate; claiming that
// the toggle succeeded would mislead clients and corrupt migration markers.
func SetBrowserEnabled(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid instance ID")
		return
	}
	if !middleware.CanAccessInstance(r, uint(id)) {
		writeError(w, http.StatusForbidden, "Access denied")
		return
	}
	var inst database.Instance
	if err := database.DB.First(&inst, uint(id)).Error; err != nil {
		writeError(w, http.StatusNotFound, "Instance not found")
		return
	}
	writeError(w, http.StatusGone, "browser_enabled gate is no longer supported")
}

func ReorderInstances(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OrderedIDs []uint `json:"ordered_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if len(body.OrderedIDs) == 0 {
		writeError(w, http.StatusBadRequest, "ordered_ids is required")
		return
	}

	tx := database.DB.Begin()
	for i, id := range body.OrderedIDs {
		if err := tx.Model(&database.Instance{}).Where("id = ?", id).Update("sort_order", i+1).Error; err != nil {
			tx.Rollback()
			writeError(w, http.StatusInternalServerError, "Failed to reorder instances")
			return
		}
	}
	tx.Commit()
	w.WriteHeader(http.StatusNoContent)
}

type openclawConfigBatchOperation struct {
	Path  string      `json:"path"`
	Value interface{} `json:"value"`
}

// buildOpenClawConfigBatch builds the complete provider/model desired state for
// one atomic OpenClaw config mutation. The four paths are interdependent: a
// custom provider must exist while its provider-qualified model is selected.
func buildOpenClawConfigBatch(models []string, providersJSON string, audioTranscription bool) (string, error) {
	operations := make([]openclawConfigBatchOperation, 0, 5)
	if providersJSON != "" {
		var providers interface{}
		if err := json.Unmarshal([]byte(providersJSON), &providers); err != nil {
			return "", fmt.Errorf("decode providers JSON: %w", err)
		}
		operations = append(operations, openclawConfigBatchOperation{Path: "models.providers", Value: providers})
	}
	if len(models) > 0 {
		modelConfig := map[string]interface{}{"primary": models[0], "fallbacks": []string{}}
		if len(models) > 1 {
			modelConfig["fallbacks"] = models[1:]
		}
		modelsMap := make(map[string]interface{}, len(models))
		for _, model := range models {
			modelsMap[model] = map[string]interface{}{}
		}
		operations = append(operations,
			openclawConfigBatchOperation{Path: "agents.defaults.model", Value: modelConfig},
			openclawConfigBatchOperation{Path: "agents.defaults.models", Value: modelsMap},
			openclawConfigBatchOperation{Path: "agents.defaults.modelPolicy.allow", Value: models},
		)
	}
	if audioTranscription {
		// This joins the existing initial config transaction rather than adding
		// another boot command, so enabling transcription does not create a
		// per-feature startup tax.
		operations = append(operations, openclawConfigBatchOperation{Path: "tools.media", Value: managedAudioTranscriptionConfig()})
	}
	if len(operations) == 0 {
		return "", nil
	}
	batch, err := json.Marshal(operations)
	if err != nil {
		return "", fmt.Errorf("marshal config batch: %w", err)
	}
	return string(batch), nil
}

func resolveGatewayProviders(inst database.Instance) map[string]LLMProxyProvider {
	return resolveLLMProviders(inst)
}

// agentClientFor resolves the agent Client for an instance. A seam so tests
// can substitute a fake client.
var agentClientFor = func(ctx context.Context, instanceID uint) (agentshim.Client, error) {
	return agentshim.DefaultFactory().ForInstance(ctx, instanceID)
}

// ConfigureInstance sets the model configuration and gateway providers on a
// running instance. It builds the agent-agnostic LLM routing document and
// hands it to the instance's agent Client (via the agentshim factory), which
// applies it however the agent needs — the shim's `configure-llm` verb, or
// the openclaw CLI for legacy pre-shim OpenClaw images.
//
// gatewayProviders (optional) maps provider key → gateway auth key for routing
// the agent's LLM traffic through the internal proxy's LLM route.
// gatewayPort is the port the internal proxy listens on (typically 40001).
func ConfigureInstance(ctx context.Context, ops orchestrator.ContainerOrchestrator, instanceID uint, name string, models []string, gatewayProviders map[string]LLMProxyProvider, gatewayPort int) {
	if len(models) == 0 && len(gatewayProviders) == 0 {
		return
	}

	if !waitForRunning(ctx, ops, name, 120*time.Second) {
		log.Printf("Timed out waiting for %s to start; models not configured", utils.SanitizeForLog(name))
		return
	}

	routing := buildLLMRouting(models, gatewayProviders, gatewayPort)
	client, err := agentClientFor(ctx, instanceID)
	if err != nil {
		log.Printf("Failed to resolve agent for %s: %v", utils.SanitizeForLog(name), err)
		return
	}
	// Ask for a dialect the agent actually speaks (meta llm.styles); a shim
	// that only speaks e.g. the anthropic dialect rejects style "openai".
	if caps, err := client.Capabilities(ctx); err == nil {
		routing.Style = agentshim.PickLLMStyle(caps.LLMStyles)
	}
	if err := client.ConfigureLLM(ctx, routing); err != nil {
		log.Printf("Failed to configure models/providers for %s: %v", utils.SanitizeForLog(name), err)
		return
	}
	log.Printf("Models and providers configured for %s", utils.SanitizeForLog(name))
}

func waitForRunning(ctx context.Context, ops orchestrator.ContainerOrchestrator, name string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, err := ops.GetInstanceStatus(ctx, name)
		if err == nil && status == "running" {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
	return false
}
