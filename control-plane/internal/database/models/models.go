// Package models holds the GORM model definitions used by the control
// plane database. It is split out from the database package so that the
// internal/database/migrations subpackage can reference model types
// (for the GORM Migrator interface) without creating an import cycle
// with the parent database package.
//
// The database package re-exports every type defined here via type
// aliases for backward compatibility, so existing callers using
// `database.Instance{}` etc. continue to work unchanged. New code may
// import either package — the underlying types are identical.
package models

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// BeforeCreate fills Instance.UUID with a fresh v4 UUID when the row is
// created without one. The migration backfills pre-existing rows.
func (i *Instance) BeforeCreate(_ *gorm.DB) error {
	if i.UUID == "" {
		i.UUID = uuid.New().String()
	}
	return nil
}

// AgentTypeOpenClaw is the agent type every pre-shim instance runs. It is
// the implicit value of an empty Instance.AgentType (see EffectiveAgentType).
const AgentTypeOpenClaw = "openclaw"

// EffectiveAgentType returns the instance's agent type, treating the empty
// string as "openclaw". Mirrors the IsLegacyEmbedded philosophy: rows that
// pre-date the column store "" and must keep behaving exactly as before the
// upgrade. All code MUST read this accessor, never the raw AgentType field.
func (i *Instance) EffectiveAgentType() string {
	if i.AgentType == "" {
		return AgentTypeOpenClaw
	}
	return i.AgentType
}

// IsLegacyEmbedded reports whether the given container image refers to the
// legacy combined agent+browser image. Legacy instances run Chromium and VNC
// inside the same container as OpenClaw and use the agent's reverse VNC tunnel
// for desktop streaming. Anything else (typically claworc/openclaw:latest)
// is treated as the on-demand browser-pod layout.
//
// Empty string is treated as legacy: pre-upgrade instances often store ""
// and rely on default_container_image. Treating "" as legacy preserves their
// behavior across the upgrade; new instances created via the API are
// populated with the explicit default_agent_image string at creation time.
func IsLegacyEmbedded(containerImage string) bool {
	if containerImage == "" {
		return true
	}
	return strings.Contains(containerImage, "openclaw-vnc-")
}

type Skill struct {
	ID              uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	Slug            string    `gorm:"uniqueIndex;not null" json:"slug"`
	Name            string    `gorm:"not null" json:"name"`
	Summary         string    `json:"summary"`
	RequiredEnvVars string    `gorm:"type:text;default:'[]'" json:"-"` // JSON []string of env var names the skill declares it needs
	CreatedAt       time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

type Instance struct {
	ID uint `gorm:"primaryKey;autoIncrement" json:"id"`
	// UUID is a stable, non-enumerable identifier used in webhook URLs and
	// any other surface that should not leak the sequential ID. Auto-filled
	// by BeforeCreate; backfilled for pre-existing rows by migration 00007.
	UUID        string `gorm:"uniqueIndex" json:"uuid"`
	Name        string `gorm:"uniqueIndex;not null" json:"name"`
	DisplayName string `gorm:"not null" json:"display_name"`
	// AgentType identifies which agent implementation the instance's image
	// runs ("openclaw", "hermes", "nanoclaw", "custom" — see
	// agentshim.Types()). Empty means "openclaw" (pre-shim rows); always read
	// via EffectiveAgentType(), never the raw field. Backfilled to "openclaw"
	// for pre-existing rows by migration 00013.
	AgentType       string `gorm:"default:''" json:"agent_type"`
	Status          string `gorm:"not null;default:creating" json:"status"`
	CPURequest      string `gorm:"default:500m" json:"cpu_request"`
	CPULimit        string `gorm:"default:2000m" json:"cpu_limit"`
	MemoryRequest   string `gorm:"default:1Gi" json:"memory_request"`
	MemoryLimit     string `gorm:"default:4Gi" json:"memory_limit"`
	StorageHomebrew string `gorm:"default:10Gi" json:"storage_homebrew"`
	StorageHome     string `gorm:"default:10Gi" json:"storage_home"`
	BraveAPIKey     string `json:"-"`
	ContainerImage  string `json:"container_image"`
	// DockerSocketEnabled grants this instance access to the Docker host daemon.
	DockerSocketEnabled bool   `gorm:"not null;default:false" json:"docker_socket_enabled"`
	VNCResolution       string `json:"vnc_resolution"`
	GatewayToken        string `json:"-"`
	// ConnectionSecret authenticates this instance to the internal proxy's
	// /connections/ Composio broker. Fernet-encrypted at rest; lazily generated
	// and re-ensured on every (re)create so the CLAWORC_CONNECTION_SECRET env var
	// is always present. ConnectionSecretHash is a SHA-256 of the plaintext, kept
	// indexed so the proxy can resolve the instance without decrypting every row.
	ConnectionSecret     string `json:"-"`
	ConnectionSecretHash string `gorm:"index" json:"-"`
	ModelsConfig         string `gorm:"type:text;default:'{}'" json:"-"` // JSON: {"disabled":["model"],"extra":["model"]}
	DefaultModel         string `gorm:"default:''" json:"-"`
	LogPaths             string `gorm:"type:text;default:''" json:"log_paths"`          // JSON: {"openclaw":"/custom/path.log",...}
	AllowedSourceIPs     string `gorm:"type:text;default:''" json:"allowed_source_ips"` // Comma-separated IPs/CIDRs for SSH connection restrictions
	EnabledProviders     string `gorm:"type:text;default:'[]'" json:"-"`                // JSON array of LLMProvider IDs enabled for this instance
	Timezone             string `gorm:"default:''" json:"timezone"`
	UserAgent            string `gorm:"default:''" json:"user_agent"`
	EnvVars              string `gorm:"type:text;default:'{}'" json:"-"`               // JSON map KEY -> fernet-encrypted value
	PodAnnotations       string `gorm:"type:text;default:'{}'" json:"pod_annotations"` // JSON map[string]string
	NodeSelector         string `gorm:"type:text;default:'{}'" json:"node_selector"`   // JSON map[string]string
	Tolerations          string `gorm:"type:text;default:'[]'" json:"tolerations"`     // JSON []Toleration
	Affinity             string `gorm:"type:text;default:''"   json:"affinity"`        // JSON corev1.Affinity or ""
	// Outbound proxy (see internal/outboundproxy, docs/proxy.md). ProxyMode is
	// "inherit" (global default_proxy_url), "custom" (ProxyURL) or "off".
	// ProxyURL is a Fernet-encrypted scheme://user:pass@host:port.
	ProxyMode string `gorm:"default:''" json:"-"`
	ProxyURL  string `gorm:"default:''" json:"-"`
	// ServiceAccountAnnotations are applied to the per-instance ServiceAccount
	// claworc creates and mounts into the pod (e.g. for external secret-store
	// auth methods keyed off SA identity). The SA name itself is derived from
	// the instance name, not user-configurable.
	ServiceAccountAnnotations string `gorm:"type:text;default:'{}'" json:"service_account_annotations"` // JSON map[string]string
	// Ports are additional TCP ports exposed by the pod and published via a
	// ClusterIP Service of the same name as the instance. Empty for OpenClaw
	// agents (SSH-only, no Service); used by non-agent workloads that need
	// their own ingress-routable port.
	Ports     string `gorm:"type:text;default:'[]'" json:"ports"` // JSON []orchestrator.PortSpec
	SortOrder int    `gorm:"not null;default:0" json:"sort_order"`
	// On-demand browser-pod fields. Only consulted when ContainerImage does
	// not match IsLegacyEmbedded(). All four are optional and fall back to
	// admin-level defaults from the settings table.
	BrowserProvider    string `gorm:"default:''" json:"browser_provider"` // "kubernetes" | "docker" | future: "cloudflare"
	BrowserImage       string `gorm:"default:''" json:"browser_image"`    // e.g. claworc/chromium-browser:latest
	BrowserIdleMinutes *int   `json:"browser_idle_minutes,omitempty"`     // overrides default_browser_idle_minutes
	BrowserStorage     string `gorm:"default:''" json:"browser_storage"`  // PVC size, e.g. "10Gi"
	// VirtualAuthenticator selects the simulated WebAuthn device(s) installed
	// into the on-demand browser via CDP: "" (off), "platform" (built-in
	// fingerprint reader), "security_key" (USB key) or "both". See
	// internal/browserauthn and docs/virtual-authenticator.md.
	VirtualAuthenticator string `gorm:"default:''" json:"virtual_authenticator"`
	// BrowserActive toggles whether the browser pane is shown next to the chat
	// on this instance's page. Toggling it off also stops the browser pod.
	BrowserActive bool `gorm:"not null;default:true" json:"browser_active"`
	// BrowserEnabled is a historical fork migration marker, not a browser gate.
	// False is retained until remote OpenClaw configuration is reconciled.
	BrowserEnabled bool `gorm:"not null;default:true" json:"browser_enabled"`
	// MemorySettings is a JSON MemorySettings override object (builtin
	// OpenClaw memory engine: embedding provider, search knobs, citations,
	// session-transcript indexing) merged field-wise on top of the global
	// default_memory_settings setting; instance wins.
	MemorySettings string `gorm:"type:text;default:'{}'" json:"-"`
	// SearchProvider overrides the global default_search_provider setting for
	// this instance's OpenClaw web_search tool. "" = inherit the global
	// default (which itself defaults to "", i.e. leave OpenClaw's own
	// auto-detection alone); "brave" pins the Brave Search provider and wires
	// up its API key. See internal/handlers/search.go.
	SearchProvider string `gorm:"default:''" json:"search_provider"`
	// ContextEngine overrides the global default_context_engine setting for
	// this instance's OpenClaw plugins.slots.contextEngine selection. "" =
	// inherit the global default (which itself defaults to "legacy");
	// otherwise "legacy" or "lossless-claw". See
	// internal/handlers/contextengine.go.
	ContextEngine string `gorm:"default:''" json:"context_engine"`
	// ContextEngineSettings is a JSON LosslessClawSettings override object
	// merged on top of the global default_context_engine_settings setting
	// (field-wise; instance wins). Only meaningful when the effective context
	// engine is "lossless-claw".
	ContextEngineSettings string `gorm:"type:text;default:'{}'" json:"-"`
	// SessionResetSettings is a JSON override for OpenClaw's core session.reset
	// policy, merged on top of the global default_session_reset setting.
	SessionResetSettings string `gorm:"type:text;default:'{}'" json:"-"`
	// SlackConfig holds the structured per-instance Slack connection settings
	// (enabled flag, channel allowlist, DM policy) as JSON. It is rendered
	// into the agent's OpenClaw `channels.slack` config block at boot via the
	// OPENCLAW_INITIAL_SLACK env var and pushed over SSH on edit. Tokens are
	// NOT stored here — they live in EnvVars as SLACK_BOT_TOKEN /
	// SLACK_APP_TOKEN so OpenClaw's env fallback picks them up and no
	// plaintext token ever lands in the config file. Empty = never configured.
	SlackConfig string `gorm:"type:text;default:''" json:"-"`
	// DiscordConfig is the Discord counterpart of SlackConfig: enabled flag,
	// guild/channel allowlist, and DM policy as JSON, rendered into the
	// agent's OpenClaw `channels.discord` block at boot via the
	// OPENCLAW_INITIAL_DISCORD env var and pushed over SSH on edit. The bot
	// token lives in EnvVars as DISCORD_BOT_TOKEN (OpenClaw's env fallback
	// for the default account). Empty = never configured.
	DiscordConfig string `gorm:"type:text;default:''" json:"-"`
	// ConnectorRuntimeToken is this instance's scoped OpenConnector runtime
	// token (fernet-encrypted at rest), minted by the control plane against
	// the shared managed connector service when connector_enabled is on and
	// injected into the container as OOMOL_CONNECT_RUNTIME_TOKEN /
	// OPEN_CONNECTOR_BASE_URL. Empty = the agent has no managed connector
	// access (feature off, or minting hasn't happened yet). See
	// internal/handlers/connector.go.
	ConnectorRuntimeToken string `json:"-"`
	// ConnectorTokenID is the connector's own stable record ID for
	// ConnectorRuntimeToken (returned once at mint time alongside the
	// plaintext token). Needed to revoke the token via DELETE
	// /api/runtime-tokens/:id when the instance is deleted or the connector
	// feature is turned off for it; the plaintext token itself cannot be
	// looked back up from the connector's own API once minted.
	ConnectorTokenID string `gorm:"default:''" json:"-"`
	// ConnectorMCPEnabled is the per-instance opt-in for the managed
	// OpenConnector integration. Before this field existed, every instance
	// got a scoped runtime token the moment connector_enabled was turned on
	// globally; that is no longer the default -- an operator now has to opt
	// each agent in individually. When true (and connector_enabled is also
	// on), the control plane mints a scoped runtime token for this instance
	// (see ensureInstanceConnectorToken) and registers it as an MCP server
	// (mcp.servers.open-connector) in the agent's own OpenClaw config (see
	// buildConnectorMCPConfig/applyConnectorMCPConfig), so the agent can call
	// OpenConnector actions as MCP tools. When false, any previously minted
	// token is revoked and the MCP server entry is removed. Defaults to
	// false.
	ConnectorMCPEnabled bool `gorm:"not null;default:false" json:"connector_mcp_enabled"`
	// ConnectorAdminAccessEnabled is a second, independent per-instance
	// opt-in: when true (and connector_enabled is also on), the shared
	// connector's own admin bearer token is injected into this instance's
	// container as OOMOL_CONNECT_ADMIN_TOKEN, letting the agent itself call
	// OpenConnector's admin API directly (e.g. to manage its own runtime
	// tokens/policy) instead of only the scoped grant
	// ConnectorMCPEnabled's runtime token carries. This is a materially
	// bigger blast radius -- full admin control of the shared connector,
	// not just this agent's own scoped grant -- so it is a separate opt-in
	// rather than implied by ConnectorMCPEnabled. Defaults to false. See
	// buildConnectorAdminEnvVars.
	ConnectorAdminAccessEnabled bool `gorm:"not null;default:false" json:"connector_admin_access_enabled"`
	// SecretGrants is a JSON []SecretGrant array naming the shared OpenBao
	// secret sets (see SharedSecretSet) this instance is granted access to,
	// beyond its own always-on, always-read-write agent namespace
	// (secret/agents/<uuid>/*, implicit and not represented here). Rendered
	// into the instance's OpenBao policy by
	// internal/handlers/openbao.go:applyInstanceOpenbaoPolicy. Empty/"[]" =
	// no shared-set access beyond the agent's own namespace.
	SecretGrants string `gorm:"type:text;default:'[]'" json:"secret_grants"`
	// OpenbaoToken is this instance's long-lived, orphaned OpenBao token
	// (fernet-encrypted at rest), minted once by the control plane and
	// injected into the container as BAO_TOKEN / BAO_ADDR, the names the
	// baked-in bao CLI reads. The
	// token's value never changes once minted; only the OpenBao policy
	// attached to it is rewritten when SecretGrants changes. Empty = the
	// instance has no OpenBao access yet (feature off, or minting hasn't
	// happened). See internal/handlers/openbao.go.
	OpenbaoToken string    `json:"-"`
	TeamID       uint      `gorm:"not null;default:1;index" json:"team_id"`
	CreatedAt    time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// SecretGrant names one shared OpenBao secret set an instance is granted
// access to, and at what capability level.
type SecretGrant struct {
	SetName    string `json:"set_name"`
	Capability string `json:"capability"` // "read" or "write"
}

// ParseSecretGrants deserializes Instance.SecretGrants. Malformed or empty
// input yields an empty (non-nil) slice, matching the
// ParseSharedFolderInstanceIDs convention used elsewhere in this file.
func ParseSecretGrants(raw string) []SecretGrant {
	if raw == "" || raw == "[]" {
		return []SecretGrant{}
	}
	var grants []SecretGrant
	json.Unmarshal([]byte(raw), &grants)
	if grants == nil {
		grants = []SecretGrant{}
	}
	return grants
}

// EncodeSecretGrants serializes a []SecretGrant back to its stored JSON
// form. Never returns an error: json.Marshal cannot fail on this type.
func EncodeSecretGrants(grants []SecretGrant) string {
	if grants == nil {
		grants = []SecretGrant{}
	}
	b, _ := json.Marshal(grants)
	return string(b)
}

// Team groups instances and users together. A "Default Team" is seeded
// on first migration when no teams exist.
type Team struct {
	ID          uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	Name        string    `gorm:"uniqueIndex;not null;size:100" json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt   time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// TeamMember associates a User with a Team and assigns a per-team Role.
// Role values: "user" (regular member, requires UserInstance grant for
// instance access) or "manager" (full access to all team instances and
// can create/start/stop them).
type TeamMember struct {
	TeamID    uint      `gorm:"primaryKey" json:"team_id"`
	UserID    uint      `gorm:"primaryKey" json:"user_id"`
	Role      string    `gorm:"not null;default:user" json:"role"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
}

// TeamProvider whitelists which global LLMProviders (those with
// InstanceID == nil) are available to a Team's instances.
type TeamProvider struct {
	TeamID     uint `gorm:"primaryKey" json:"team_id"`
	ProviderID uint `gorm:"primaryKey" json:"provider_id"`
}

// BrowserSession tracks the lifecycle of an instance's on-demand browser pod
// (or, in the future, an external SaaS browser session). One row per Instance;
// the row exists from the moment the instance is created in non-legacy mode
// and persists across pod spawn/reap cycles. Status transitions
// "stopped" → "starting" → "running" → "stopped" (via idle reaper) → ...
type BrowserSession struct {
	InstanceID  uint       `gorm:"primaryKey" json:"instance_id"`
	Provider    string     `gorm:"not null;default:''" json:"provider"`    // "kubernetes" | "docker" | "cloudflare"
	Status      string     `gorm:"not null;default:stopped" json:"status"` // stopped|starting|running|error
	Image       string     `gorm:"default:''" json:"image"`                // for K8s/Docker; empty for SaaS
	PodName     string     `gorm:"default:''" json:"pod_name"`             // K8s deployment / Docker container name
	ProviderRef string     `gorm:"default:''" json:"provider_ref"`         // opaque provider session id
	LastUsedAt  time.Time  `gorm:"autoCreateTime" json:"last_used_at"`
	StartedAt   time.Time  `json:"started_at"`
	StoppedAt   *time.Time `json:"stopped_at,omitempty"`
	ErrorMsg    string     `gorm:"type:text" json:"error_msg,omitempty"`
	UpdatedAt   time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

// ProviderModel represents a model entry in the OpenClaw provider config.
type ProviderModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// API overrides the provider-level api adapter for this one model, matching
	// OpenClaw's ModelDefinitionConfig.api ("Optional API adapter override for
	// this model"). Empty means inherit the provider's api. Needed because
	// OpenAI's native endpoint refuses function tools alongside reasoning_effort
	// on /v1/chat/completions and requires /v1/responses for reasoning models.
	API           string             `json:"api,omitempty"`
	Reasoning     bool               `json:"reasoning,omitempty"`
	Input         []string           `json:"input,omitempty"`
	ContextWindow *int               `json:"contextWindow,omitempty"`
	MaxTokens     *int               `json:"maxTokens,omitempty"`
	Cost          *ProviderModelCost `json:"cost,omitempty"`
}

// ProviderModelCost holds per-token cost information.
type ProviderModelCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

// LLMProvider stores admin-defined LLM provider configuration. Each provider
// represents an upstream LLM service (e.g. Anthropic, OpenAI, a self-hosted
// Ollama instance) accessed via an OpenAI-compatible base URL through the
// internal proxy's LLM route.
//
// Global providers (InstanceID == nil) are shared across all instances.
// Instance-specific providers (InstanceID != nil) belong to a single instance.
//
// The APIKey field holds the Fernet-encrypted real API key for the upstream
// service. It is tagged json:"-" so it is never serialized into API responses;
// consumers that need a display value should decrypt and mask it explicitly.
type LLMProvider struct {
	ID         uint   `gorm:"primaryKey;autoIncrement" json:"id"`
	Key        string `gorm:"not null;size:100;uniqueIndex:idx_provider_key_instance" json:"key"` // URL-safe key: "anthropic", "anthropic-2"
	InstanceID *uint  `gorm:"uniqueIndex:idx_provider_key_instance" json:"instance_id,omitempty"` // NULL = global, set = instance-specific
	Provider   string `gorm:"size:100" json:"provider"`                                           // catalog provider key, empty for custom
	Name       string `gorm:"not null" json:"name"`                                               // display name
	BaseURL    string `gorm:"not null" json:"base_url"`                                           // OpenAI-compat base URL for this provider
	APIType    string `gorm:"size:100;default:'openai-completions'" json:"api_type"`
	APIKey     string `gorm:"type:text;default:''" json:"-"`   // Fernet-encrypted upstream API key
	Models     string `gorm:"type:text;default:'[]'" json:"-"` // JSON []ProviderModel
	// OAuth credentials for providers that authenticate via OAuth instead of a
	// static API key (currently: openai-codex-responses against ChatGPT).
	// All four are zero-valued for static-key providers. Explicit column names
	// keep the schema readable (oauth_* rather than the o_auth_* GORM would
	// derive from CamelCase by default).
	OAuthAccessToken  string    `gorm:"column:oauth_access_token;type:text;default:''" json:"-"`  // Fernet-encrypted
	OAuthRefreshToken string    `gorm:"column:oauth_refresh_token;type:text;default:''" json:"-"` // Fernet-encrypted
	OAuthExpiresAt    int64     `gorm:"column:oauth_expires_at;default:0" json:"-"`               // unix ms; 0 = not connected
	OAuthAccountID    string    `gorm:"column:oauth_account_id;default:''" json:"-"`              // chatgpt-account-id (plain)
	OAuthEmail        string    `gorm:"column:oauth_email;default:''" json:"-"`                   // for display
	CreatedAt         time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// ParseProviderModels deserializes the raw JSON models field.
func ParseProviderModels(raw string) []ProviderModel {
	if raw == "" || raw == "[]" {
		return []ProviderModel{}
	}
	var models []ProviderModel
	json.Unmarshal([]byte(raw), &models)
	if models == nil {
		return []ProviderModel{}
	}
	return models
}

// LLMProxyKey is a per-instance per-provider virtual key issued to OpenClaw
// instances. OpenClaw presents it as the auth token when calling the internal
// proxy's LLM route ("/"); the proxy resolves it to the real provider credential.
type LLMProxyKey struct {
	ID         uint        `gorm:"primaryKey;autoIncrement"`
	InstanceID uint        `gorm:"not null;uniqueIndex:idx_lpk_inst_prov"`
	ProviderID uint        `gorm:"not null;uniqueIndex:idx_lpk_inst_prov"` // FK → LLMProvider.ID
	VirtualKey string      `gorm:"not null;uniqueIndex"`                   // "claworc-vk-<random>"
	Provider   LLMProvider `gorm:"foreignKey:ProviderID"`
}

// LLMRequestLog records each proxied LLM request for auditing and usage tracking.
type LLMRequestLog struct {
	ID                uint      `gorm:"primaryKey;autoIncrement"`
	InstanceID        uint      `gorm:"not null;index"`
	ProviderID        uint      `gorm:"not null"`
	ModelID           string    `gorm:"not null"`
	InputTokens       int       `gorm:"not null;default:0"`
	OutputTokens      int       `gorm:"not null;default:0"`
	CachedInputTokens int       `gorm:"not null;default:0"`
	CostUSD           float64   `gorm:"not null;default:0"`
	StatusCode        int       `gorm:"not null"`
	LatencyMs         int64     `gorm:"not null"`
	ErrorMessage      string    `gorm:"type:text"`
	RequestedAt       time.Time `gorm:"not null;index"`
}

// ComposioConnection is a third-party OAuth connection (Gmail, Google Analytics,
// …) linked to an instance via Composio. Credentials never touch the control
// plane — Composio holds the OAuth tokens, keyed by the per-instance user_id.
// The fields below are opaque Composio identifiers, not secrets.
type ComposioConnection struct {
	ID                         uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	InstanceID                 uint      `gorm:"not null;index" json:"instance_id"`
	ToolkitSlug                string    `gorm:"not null" json:"toolkit_slug"`
	Name                       string    `gorm:"not null" json:"name"`
	ComposioConnectedAccountID string    `gorm:"index" json:"-"`
	AuthConfigID               string    `json:"-"`
	Status                     string    `gorm:"not null;default:INITIATED" json:"status"` // INITIATED|ACTIVE|FAILED|EXPIRED
	AccountLabel               string    `gorm:"default:''" json:"account_label"`
	CreatedAt                  time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt                  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// ComposioAuthConfig caches the Composio-managed auth_config id created per
// toolkit, so we reuse one auth config across all instances/connections of that
// toolkit instead of creating a new one each time.
type ComposioAuthConfig struct {
	ToolkitSlug  string    `gorm:"primaryKey" json:"toolkit_slug"`
	AuthConfigID string    `gorm:"not null" json:"-"`
	CreatedAt    time.Time `gorm:"autoCreateTime" json:"created_at"`
}

type Setting struct {
	Key       string    `gorm:"primaryKey" json:"key"`
	Value     string    `gorm:"not null" json:"value"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

type User struct {
	ID                 uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	Username           string     `gorm:"uniqueIndex;not null;size:64" json:"username"`
	PasswordHash       string     `gorm:"not null" json:"-"`
	Role               string     `gorm:"not null;default:user" json:"role"`
	CanCreateInstances bool       `gorm:"not null;default:false" json:"can_create_instances"`
	LastLoginAt        *time.Time `json:"last_login_at,omitempty"`
	CreatedAt          time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt          time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

type UserInstance struct {
	UserID     uint `gorm:"primaryKey" json:"user_id"`
	InstanceID uint `gorm:"primaryKey" json:"instance_id"`
}

type Backup struct {
	ID           uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	InstanceID   uint       `gorm:"not null;index" json:"instance_id"`
	InstanceName string     `gorm:"not null" json:"instance_name"`
	Status       string     `gorm:"not null;default:running" json:"status"`
	FilePath     string     `gorm:"not null" json:"file_path"`
	Paths        string     `gorm:"type:text;default:''" json:"paths"`
	SizeBytes    int64      `json:"size_bytes"`
	ErrorMessage string     `gorm:"type:text" json:"error_message,omitempty"`
	Note         string     `gorm:"type:text" json:"note"`
	CreatedAt    time.Time  `gorm:"autoCreateTime" json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
}

type BackupSchedule struct {
	ID             uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	InstanceIDs    string     `gorm:"type:text;not null" json:"instance_ids"`
	TeamIDs        string     `gorm:"type:text;default:'[]'" json:"team_ids"`
	CronExpression string     `gorm:"not null" json:"cron_expression"`
	Paths          string     `gorm:"type:text;not null;default:'[\"HOME\"]'" json:"paths"`
	RetentionDays  int        `gorm:"not null;default:0" json:"retention_days"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	NextRunAt      *time.Time `json:"next_run_at,omitempty"`
	CreatedAt      time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt      time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

// SharedSecretSet is an admin-created named group of OpenBao secrets,
// living at the KV v2 path secret/shared/<Name>/*. Instances get access to
// it (read or write) via their own Instance.SecretGrants entries; the set
// itself carries no members list — grants are owned by the Instance side,
// mirroring how SharedFolder.InstanceIDs is the other way around for
// folders. Created/deleted ad hoc from the Settings UI (see
// internal/handlers/openbao.go).
type SharedSecretSet struct {
	ID uint `gorm:"primaryKey;autoIncrement" json:"id"`
	// Name is used verbatim as the secret/shared/<Name>/ path segment.
	// Restricted to a conservative charset at the API layer (see
	// handlers.validateSecretSetName) to keep paths predictable; OpenBao
	// itself would tolerate a wider set of characters.
	Name      string    `gorm:"uniqueIndex;not null" json:"name"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// SharedFolder represents a named shared volume that can be mounted into
// multiple instances at the same path. InstanceIDs is a JSON array of
// instance IDs this folder is mapped to.
type SharedFolder struct {
	ID          uint   `gorm:"primaryKey;autoIncrement" json:"id"`
	Name        string `gorm:"not null" json:"name"`
	MountPath   string `gorm:"not null" json:"mount_path"`
	OwnerID     uint   `gorm:"not null;index" json:"owner_id"`
	InstanceIDs string `gorm:"type:text;default:'[]'" json:"-"` // JSON array of uint IDs
	TeamIDs     string `gorm:"type:text;default:'[]'" json:"-"` // JSON array of uint team IDs
	// HostPath, when non-empty, makes this folder a host bind mount backed by
	// the given host directory instead of a managed volume/PVC. It is gated by
	// the CLAWORC_ALLOWED_HOST_MOUNTS allowlist and is immutable after creation.
	HostPath string `gorm:"type:text;default:''" json:"host_path"`
	// ReadOnly controls whether a host-backed mount is mounted read-only.
	// Host-backed folders default to read-only (enforced in the create handler).
	// No GORM `default` tag here on purpose: with one, GORM treats a false value
	// as "unset" and lets the DB default win, so an explicit read-write choice
	// would be silently flipped back to read-only on insert.
	ReadOnly bool `json:"read_only"`
	// MemoryIndex marks this folder for inclusion in every attached
	// instance's builtin OpenClaw memory index (memory.search.extraPaths).
	// No GORM `default` tag for the same reason as ReadOnly above.
	MemoryIndex bool `json:"memory_index"`
	// MemoryIndexPattern is the root-relative glob applied within the folder
	// when indexing (rendered as the `pattern` half of a
	// `{path, pattern}` extraPaths entry). "" indexes the whole folder.
	MemoryIndexPattern string    `gorm:"default:''" json:"memory_index_pattern"`
	CreatedAt          time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt          time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// ParseSharedFolderInstanceIDs deserializes the JSON instance IDs field.
func ParseSharedFolderInstanceIDs(raw string) []uint {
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

// EncodeSharedFolderInstanceIDs serializes instance IDs to JSON.
func EncodeSharedFolderInstanceIDs(ids []uint) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// ParseTeamIDs deserializes a JSON-encoded `[]uint` of team IDs. Used by both
// SharedFolder.TeamIDs and BackupSchedule.TeamIDs.
func ParseTeamIDs(raw string) []uint {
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

// EncodeTeamIDs serializes team IDs to JSON.
func EncodeTeamIDs(ids []uint) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// KanbanBoard is a global Kanban board grouping tasks dispatched to OpenClaw
// instances. EligibleInstances is a JSON array of Instance IDs that the
// moderator may choose from when routing tasks created on this board.
type KanbanBoard struct {
	ID                uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	Name              string    `gorm:"not null" json:"name"`
	Description       string    `gorm:"type:text" json:"description"`
	EligibleInstances string    `gorm:"type:text;default:'[]'" json:"-"` // JSON []uint
	CreatedAt         time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// KanbanTask is one card on a Kanban board. Status moves through
// todo → dispatching → in_progress → done|failed. AssignedInstanceID is set
// by the moderator's dispatch step.
type KanbanTask struct {
	ID                   uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	BoardID              uint      `gorm:"not null;index" json:"board_id"`
	Title                string    `gorm:"not null" json:"title"`
	Description          string    `gorm:"type:text" json:"description"`
	Status               string    `gorm:"not null;default:todo" json:"status"`
	AssignedInstanceID   *uint     `gorm:"index" json:"assigned_instance_id,omitempty"`
	OpenClawSessionID    string    `json:"openclaw_session_id"`
	OpenClawRunID        string    `json:"openclaw_run_id"`
	EvaluatorProviderKey string    `json:"evaluator_provider_key"`
	EvaluatorModel       string    `json:"evaluator_model"`
	CreatedAt            time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt            time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// KanbanComment captures both moderator-authored notes and streamed agent
// output. The "assistant" comment for a run is appended to in place as
// chunks arrive over the gateway WebSocket.
type KanbanComment struct {
	ID                uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	TaskID            uint      `gorm:"not null;index" json:"task_id"`
	Kind              string    `gorm:"not null" json:"kind"` // routing|assistant|tool|moderator|evaluation|error
	Author            string    `json:"author"`
	Body              string    `gorm:"type:text" json:"body"`
	OpenClawSessionID string    `json:"openclaw_session_id"`
	CreatedAt         time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// KanbanArtifact is a file the agent explicitly mentioned in chat output and
// the moderator pulled from the instance workspace via SSH.
type KanbanArtifact struct {
	ID          uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	TaskID      uint      `gorm:"not null;index" json:"task_id"`
	Path        string    `gorm:"not null" json:"path"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	StoragePath string    `json:"-"`
	CreatedAt   time.Time `gorm:"autoCreateTime" json:"created_at"`
}

// InstanceSoul is a cached, periodically refreshed LLM summary of an
// instance's workspace markdown plus a JSON list of its installed skill
// slugs. The moderator uses these for ranking candidates at dispatch time.
type InstanceSoul struct {
	InstanceID uint      `gorm:"primaryKey" json:"instance_id"`
	Summary    string    `gorm:"type:text" json:"summary"`
	Skills     string    `gorm:"type:text;default:'[]'" json:"-"` // JSON []string
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

type WebAuthnCredential struct {
	ID              string    `gorm:"primaryKey;size:256" json:"id"`
	UserID          uint      `gorm:"not null;index" json:"user_id"`
	Name            string    `json:"name"`
	PublicKey       []byte    `gorm:"not null" json:"-"`
	AttestationType string    `json:"-"`
	Transport       string    `json:"-"`
	SignCount       uint32    `gorm:"default:0" json:"-"`
	AAGUID          []byte    `json:"-"`
	CreatedAt       time.Time `gorm:"autoCreateTime" json:"created_at"`
}

// BrowserPasskey is a WebAuthn credential created by the virtual
// authenticator in an instance's on-demand browser. The control plane is the
// source of truth: credentials are mirrored here as they are created/used and
// re-injected into every new browser session, so they survive pod restarts.
// PrivateKey and LargeBlob are Fernet-encrypted and never returned by the API.
type BrowserPasskey struct {
	ID                uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	InstanceID        uint       `gorm:"not null;uniqueIndex:idx_browser_passkey_cred" json:"instance_id"`
	Authenticator     string     `gorm:"not null;default:platform" json:"authenticator"`                   // "platform" | "security_key"
	CredentialID      string     `gorm:"not null;size:1024;uniqueIndex:idx_browser_passkey_cred" json:"-"` // base64 (CDP encoding)
	RpID              string     `gorm:"not null;default:''" json:"rp_id"`
	UserHandle        string     `gorm:"default:''" json:"-"` // base64
	UserName          string     `gorm:"default:''" json:"user_name"`
	UserDisplayName   string     `gorm:"default:''" json:"user_display_name"`
	IsResident        bool       `gorm:"not null;default:false" json:"is_resident"`
	PrivateKey        string     `gorm:"type:text;not null" json:"-"` // Fernet(base64 PKCS#8)
	SignCount         uint32     `gorm:"not null;default:0" json:"sign_count"`
	BackupEligibility bool       `gorm:"not null;default:false" json:"-"`
	BackupState       bool       `gorm:"not null;default:false" json:"-"`
	LargeBlob         string     `gorm:"type:text;default:''" json:"-"` // Fernet(base64)
	CreatedAt         time.Time  `gorm:"autoCreateTime" json:"created_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
}

// UserSSHKey is a public key a user authenticates with against the inbound
// SSH gateway. The private key is never stored — it is generated on demand
// and handed to the user exactly once (or the user uploads their own pubkey).
type UserSSHKey struct {
	ID          uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	UserID      uint       `gorm:"not null;index" json:"user_id"`
	Name        string     `gorm:"not null;default:''" json:"name"`
	PublicKey   string     `gorm:"type:text;not null" json:"-"`                     // authorized_keys format
	Fingerprint string     `gorm:"uniqueIndex;not null;size:64" json:"fingerprint"` // ssh.FingerprintSHA256
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	CreatedAt   time.Time  `gorm:"autoCreateTime" json:"created_at"`
}
