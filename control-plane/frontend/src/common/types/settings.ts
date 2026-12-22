export interface RestartingInstance {
  id: number;
  name: string;
  display_name: string;
}

export interface Settings {
  brave_api_key: string;
  /** Masked Composio API key (e.g. "****abcd"). Empty if not configured. */
  composio_api_key: string;
  default_models: string[];
  default_container_image: string;
  default_agent_image: string;
  /** Per-agent-type default images for non-OpenClaw types (hermes/nanoclaw/custom). */
  default_agent_images: Record<string, string>;
  default_browser_image: string;
  default_vnc_resolution: string;
  default_cpu_request: string;
  default_cpu_limit: string;
  default_memory_request: string;
  default_memory_limit: string;
  default_storage_homebrew: string;
  default_storage_home: string;
  default_timezone: string;
  default_user_agent: string;
  /** Global outbound proxy (scheme://user:****@host:port, password masked). Empty if not set. */
  default_proxy_url: string;
  /** Global env vars applied to every instance. Values are masked (e.g. "****abcd"). */
  default_env_vars: Record<string, string>;
  /** Global pod placement defaults (Kubernetes only). */
  default_pod_annotations: Record<string, string>;
  default_node_selector: Record<string, string>;
  default_tolerations: import("./instance").Toleration[];
  default_affinity: string;
  /** Global ServiceAccount annotations + exposed ports defaults (Kubernetes only). */
  default_service_account_annotations: Record<string, string>;
  default_ports: import("./instance").PortSpec[];
  /** Default web-search provider for agents without an override. "" = leave OpenClaw's own auto-detection alone. */
  default_search_provider: "" | "brave";
  /** Enable inbound audio and voice-message transcription for all agents. */
  default_audio_transcription: boolean | string;
  /** Global builtin memory defaults, merged under per-agent overrides. */
  default_memory_settings: import("./instance").MemorySettings;
  /** Default OpenClaw context engine for agents without an override. "" resolves to "legacy". */
  default_context_engine: "" | "legacy" | "lossless-claw";
  /** Global lossless-claw settings defaults, merged under per-agent overrides. */
  default_context_engine_settings: import("./instance").LosslessClawSettings;
  /** Global OpenClaw core session reset defaults, shared by both context engines. */
  default_session_reset: import("./instance").SessionResetSettings;
  /** "unset" until the user has answered the consent prompt; then "opt_in" or "opt_out". */
  analytics_consent: "unset" | "opt_in" | "opt_out";
  /** Random 32-char hex ID reported alongside anonymous events. Read-only. */
  installation_id: string;
  /** Whether Claworc manages a shared OpenConnector (OOMOL Connect) deployment for agents. */
  connector_enabled: boolean | string;
  /** OpenConnector image reference, e.g. "ghcr.io/shaunbarlow/open-connector:tip". */
  connector_image: string;
  /** Requested storage capacity for the connector's data volume, e.g. "10Gi". */
  connector_storage: string;
  /** Optional OOMOL_CONNECT_ORIGIN override for OAuth redirect URLs. */
  connector_origin: string;
  /** Whether Claworc manages a shared OpenBao secrets deployment for agents. Optional -- most setups don't need it. */
  openbao_enabled: boolean | string;
  /** OpenBao image reference, e.g. "openbao/openbao:latest". */
  openbao_image: string;
  /** Requested storage capacity for OpenBao's data volume, e.g. "1Gi". */
  openbao_storage: string;
  /** Names of every configured named shared secret set (for the agent-form/detail grant picker). */
  openbao_shared_sets: string[];
  /**
   * Only populated on the PUT response when env vars changed: the set of
   * running instances the backend kicked a restart on to apply the change.
   */
  restarting_instances?: RestartingInstance[];
}

export interface SettingsUpdatePayload {
  default_models?: string[];
  brave_api_key?: string;
  composio_api_key?: string;
  default_container_image?: string;
  default_agent_image?: string;
  /** Per-agent-type default images for non-OpenClaw types. */
  default_agent_images?: Record<string, string>;
  default_vnc_resolution?: string;
  default_cpu_request?: string;
  default_cpu_limit?: string;
  default_memory_request?: string;
  default_memory_limit?: string;
  default_storage_homebrew?: string;
  default_storage_home?: string;
  default_timezone?: string;
  default_user_agent?: string;
  /** Outbound proxy URL; "" clears it. Echoing the masked value is a no-op. */
  default_proxy_url?: string;
  analytics_consent?: "opt_in" | "opt_out";
  /** Env vars to create or overwrite (plaintext values). */
  env_vars_set?: Record<string, string>;
  /** Env var names to remove. */
  env_vars_unset?: string[];
  default_pod_annotations?: Record<string, string>;
  default_node_selector?: Record<string, string>;
  default_tolerations?: import("./instance").Toleration[];
  default_affinity?: string;
  default_service_account_annotations?: Record<string, string>;
  default_ports?: import("./instance").PortSpec[];
  default_audio_transcription?: boolean;
  default_memory_settings?: import("./instance").MemorySettings;
  default_search_provider?: "" | "brave";
  default_context_engine?: "" | "legacy" | "lossless-claw";
  default_context_engine_settings?: import("./instance").LosslessClawSettings;
  default_session_reset?: import("./instance").SessionResetSettings;
  connector_enabled?: boolean | string;
  connector_image?: string;
  connector_storage?: string;
  connector_origin?: string;
  openbao_enabled?: boolean | string;
  openbao_image?: string;
  openbao_storage?: string;
}

// Keep backward compat alias
export type SettingsUpdate = SettingsUpdatePayload;

/** One Composio permission area probed by the "Test" button. */
export interface ComposioPermissionCheck {
  id: string;
  label: string;
  ok: boolean;
  status?: number;
  detail?: string;
}

/** Result of POST /settings/composio/test. Always HTTP 200 — branch on `ok`. */
export interface ComposioKeyTestResult {
  ok: boolean;
  invalid_key: boolean;
  error?: string;
  checks: ComposioPermissionCheck[];
}
