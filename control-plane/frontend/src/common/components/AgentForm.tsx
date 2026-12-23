import { useEffect, useState } from "react";
import { ChevronDown, ChevronRight } from "lucide-react";
import { useQueries } from "@tanstack/react-query";
import { useSettings } from "@common/hooks/useSettings";
import { useAgentTypes } from "@common/hooks/useAgentTypes";
import { useProviders } from "@common/hooks/useProviders";
import { useAuth } from "@common/contexts/AuthContext";
import { useHealth } from "@common/hooks/useHealth";
import { fetchCatalogProviderDetail } from "@common/api/llm";
import type { CatalogProviderDetail } from "@common/api/llm";
import ProviderModelSelector from "@common/components/ProviderModelSelector";
import EnvVarsEditor from "@common/components/EnvVarsEditor";
import SimpleKVEditor from "@common/components/SimpleKVEditor";
import TolerationsEditor from "@common/components/TolerationsEditor";
import AffinityEditor from "@common/components/AffinityEditor";
import PortsEditor from "@common/components/PortsEditor";
import SecretGrantsEditor from "@common/components/SecretGrantsEditor";
import StickyActionBar from "@common/components/StickyActionBar";
import ConfirmDialog from "@common/components/ConfirmDialog";
import SlackChannelsEditor, {
  SlackAllowBotsSelect,
  SlackDMPolicySelect,
} from "@common/components/SlackChannelsEditor";
import DiscordChannelsEditor, {
  DiscordAllowBotsSelect,
  DiscordDMPolicySelect,
} from "@common/components/DiscordChannelsEditor";
import type { InstanceCreatePayload, PortSpec, ProxyMode, SecretGrant, Toleration, VirtualAuthenticator } from "@common/types/instance";
import type { SlackChannel } from "@common/types/slack";
import type { DiscordChannelRule } from "@common/types/discord";
import AgentTypeIcon from "@common/components/AgentTypeIcon";
import { VIRTUAL_AUTHENTICATOR_HINT, VIRTUAL_AUTHENTICATOR_OPTIONS } from "@common/components/VirtualAuthenticatorSection";
import type { UserTeamMembership } from "@common/types/auth";

const AGENT_TYPE_STORAGE_KEY = "claworc.create.agentType";
const CUSTOM_IMAGE_STORAGE_KEY = "claworc.create.customImage";

// Mirrors the registry order served by /api/v1/agent-types; used to render
// the picker before the request resolves and to validate the stored value.
const FALLBACK_AGENT_TYPES: { type: string; display_name: string }[] = [
  { type: "openclaw", display_name: "OpenClaw" },
  { type: "hermes", display_name: "Hermes" },
  { type: "nanoclaw", display_name: "NanoClaw" },
  { type: "custom", display_name: "Custom" },
];

function readStoredAgentType(): string {
  try {
    const v = localStorage.getItem(AGENT_TYPE_STORAGE_KEY);
    if (v && FALLBACK_AGENT_TYPES.some((t) => t.type === v)) return v;
  } catch {
    // localStorage unavailable
  }
  return "openclaw";
}

function readStoredCustomImage(): string {
  try {
    return localStorage.getItem(CUSTOM_IMAGE_STORAGE_KEY) ?? "";
  } catch {
    return "";
  }
}

interface AgentFormProps {
  onSubmit: (payload: InstanceCreatePayload) => void;
  onCancel: () => void;
  loading?: boolean;
  teams: UserTeamMembership[];
  teamId: number | null;
  onTeamIdChange: (id: number) => void;
}

export default function AgentForm({
  onSubmit,
  onCancel,
  loading,
  teams,
  teamId,
  onTeamIdChange,
}: AgentFormProps) {
  const [displayName, setDisplayName] = useState("");
  const [cpuRequest, setCpuRequest] = useState("");
  const [cpuLimit, setCpuLimit] = useState("");
  const [memoryRequest, setMemoryRequest] = useState("");
  const [memoryLimit, setMemoryLimit] = useState("");
  const [storageHomebrew, setStorageHomebrew] = useState("");
  const [storageHome, setStorageHome] = useState("");
  const [resourcesSeeded, setResourcesSeeded] = useState(false);

  const [agentType, setAgentType] = useState(readStoredAgentType);
  const [containerImage, setContainerImage] = useState(() =>
    readStoredAgentType() === "custom" ? readStoredCustomImage() : ""
  );
  const [timezone, setTimezone] = useState("");

  const [browserImage, setBrowserImage] = useState("");
  const [vncResolution, setVncResolution] = useState("");
  const [userAgent, setUserAgent] = useState("");
  const [virtualAuthenticator, setVirtualAuthenticator] = useState<VirtualAuthenticator>("");
  const [proxyMode, setProxyMode] = useState<ProxyMode>("inherit");
  const [proxyUrl, setProxyUrl] = useState("");

  // Pod placement overrides (admin + Kubernetes only). Left undefined until
  // touched so the create payload omits them entirely and the backend falls
  // back to the configured global defaults (see resolvePlacementDefaults).
  const [podAnnotations, setPodAnnotations] = useState<Record<string, string>>({});
  const [nodeSelector, setNodeSelector] = useState<Record<string, string>>({});
  const [tolerations, setTolerations] = useState<Toleration[]>([]);
  const [affinity, setAffinity] = useState("");
  const [serviceAccountAnnotations, setServiceAccountAnnotations] = useState<Record<string, string>>({});
  const [ports, setPorts] = useState<PortSpec[]>([]);
  const [showAdvanced, setShowAdvanced] = useState(false);

  const { data: settings } = useSettings();
  const { data: agentTypes = [] } = useAgentTypes();
  const pickerTypes = agentTypes.length > 0 ? agentTypes : FALLBACK_AGENT_TYPES;

  // Remember the picker choice across visits. The custom image is persisted
  // only while Custom is selected — switching to a known type clears the
  // containerImage state, and the guard keeps that from wiping the saved name.
  useEffect(() => {
    try {
      localStorage.setItem(AGENT_TYPE_STORAGE_KEY, agentType);
    } catch {
      // localStorage unavailable
    }
  }, [agentType]);
  useEffect(() => {
    if (agentType !== "custom") return;
    try {
      localStorage.setItem(CUSTOM_IMAGE_STORAGE_KEY, containerImage);
    } catch {
      // localStorage unavailable
    }
  }, [agentType, containerImage]);

  const selectAgentType = (type: string) => {
    if (type === agentType) return;
    setAgentType(type);
    // Known types always run their configured default image; only Custom
    // takes an explicit image (seeded from the last used one, then the
    // admin-configured custom default).
    if (type === "custom") {
      const customDefault = agentTypes.find((t) => t.type === "custom")?.default_image ?? "";
      setContainerImage(readStoredCustomImage() || customDefault);
    } else {
      setContainerImage("");
    }
  };
  const { data: allProviders = [] } = useProviders();
  const openbaoAvailable = settings?.openbao_enabled === true || settings?.openbao_enabled === "true";
  const connectorAvailable = settings?.connector_enabled === true || settings?.connector_enabled === "true";
  const [connectorMcpEnabled, setConnectorMcpEnabled] = useState(false);
  const [connectorAdminAccessEnabled, setConnectorAdminAccessEnabled] = useState(false);
  const openbaoSharedSets = settings?.openbao_shared_sets ?? [];
  const { isAdmin } = useAuth();
  const { data: health } = useHealth();
  const isKubernetes = health?.orchestrator_backend === "kubernetes";

  // Seed resource fields from global defaults once settings have loaded.
  // The user can still override anything before submitting.
  useEffect(() => {
    if (resourcesSeeded || !settings) return;
    setCpuRequest(settings.default_cpu_request ?? "");
    setCpuLimit(settings.default_cpu_limit ?? "");
    setMemoryRequest(settings.default_memory_request ?? "");
    setMemoryLimit(settings.default_memory_limit ?? "");
    setStorageHomebrew(settings.default_storage_homebrew ?? "");
    setStorageHome(settings.default_storage_home ?? "");
    setResourcesSeeded(true);
  }, [settings, resourcesSeeded]);

  // Seed placement fields from global defaults once settings have loaded, same
  // "seed once, admin can override before submitting" contract as resources
  // above. Untouched fields round-trip the same default value the backend
  // would have applied anyway; an edit becomes an explicit per-instance
  // override. Gating the editors' render on `settings` below (not just
  // isAdmin/isKubernetes) avoids them mounting with stale {}/[]/"" before this
  // effect seeds the real defaults - SimpleKVEditor/TolerationsEditor/
  // AffinityEditor/PortsEditor only read their `values`/`value` prop once, at
  // mount.
  const [placementSeeded, setPlacementSeeded] = useState(false);
  useEffect(() => {
    if (placementSeeded || !settings) return;
    setPodAnnotations(settings.default_pod_annotations ?? {});
    setNodeSelector(settings.default_node_selector ?? {});
    setTolerations(settings.default_tolerations ?? []);
    setAffinity(settings.default_affinity ?? "");
    setServiceAccountAnnotations(settings.default_service_account_annotations ?? {});
    setPorts(settings.default_ports ?? []);
    setPlacementSeeded(true);
  }, [settings, placementSeeded]);

  // Fetch catalog model lists for all catalog providers
  const catalogKeys = [...new Set(allProviders.filter((p) => p.provider).map((p) => p.provider))];
  const catalogDetailResults = useQueries({
    queries: catalogKeys.map((key) => ({
      queryKey: ["catalog-provider", key],
      queryFn: () => fetchCatalogProviderDetail(key),
      staleTime: 5 * 60 * 1000,
    })),
  });
  const catalogDetailMap: Record<string, CatalogProviderDetail> = {};
  catalogKeys.forEach((key, i) => {
    if (catalogDetailResults[i]?.data) catalogDetailMap[key] = catalogDetailResults[i].data!;
  });

  // LLM proxy providers + model selection
  const [enabledProviders, setEnabledProviders] = useState<number[]>([]);
  const [providerModels, setProviderModels] = useState<Record<number, string[]>>({});
  const [defaultModel, setDefaultModel] = useState<string>("");

  // Brave key
  const [braveKey, setBraveKey] = useState("");
  // Search provider override ("" = inherit the global default)
  const [searchProvider, setSearchProvider] = useState<"" | "brave">("");

  // Per-instance env var overrides (plaintext, encrypted server-side on save)
  const [envVars, setEnvVars] = useState<Record<string, string>>({});

  // OpenBao shared secret set grants (optional; feature may be entirely off)
  const [secretGrants, setSecretGrants] = useState<SecretGrant[]>([]);

  // Slack connection (optional): configured at create time so the agent
  // connects to Slack on first boot. Tokens ride the encrypted env-var path
  // server-side (SLACK_BOT_TOKEN / SLACK_APP_TOKEN).
  const [slackEnabled, setSlackEnabled] = useState(false);
  const [slackBotToken, setSlackBotToken] = useState("");
  const [slackAppToken, setSlackAppToken] = useState("");
  const [slackChannels, setSlackChannels] = useState<SlackChannel[]>([]);
  const [slackDmPolicy, setSlackDmPolicy] = useState("");
  const [slackDmAllowFrom, setSlackDmAllowFrom] = useState<string[]>([]);
  const [slackAllowBots, setSlackAllowBots] = useState("");

  // Discord connection (optional): same contract as Slack, single bot token
  // riding the encrypted env-var path server-side (DISCORD_BOT_TOKEN).
  const [discordEnabled, setDiscordEnabled] = useState(false);
  const [discordBotToken, setDiscordBotToken] = useState("");
  const [discordChannels, setDiscordChannels] = useState<DiscordChannelRule[]>([]);
  const [discordDmPolicy, setDiscordDmPolicy] = useState("");
  const [discordDmAllowFrom, setDiscordDmAllowFrom] = useState<string[]>([]);
  const [discordAllowBots, setDiscordAllowBots] = useState("");

  const [showNoModelsWarning, setShowNoModelsWarning] = useState(false);

  // Custom agents run whatever image the user names, so it can't be empty —
  // the backend has no default to fall back to for the custom type.
  const customImageMissing = agentType === "custom" && !containerImage.trim();

  const buildPayload = (): InstanceCreatePayload | null => {
    if (!displayName.trim() || customImageMissing) return null;

    // Build provider-prefixed extra models.
    // Skip providers with stored models (custom providers) — their models are
    // pushed to the container directly from the provider definition.
    const extraModels: string[] = [];
    for (const p of allProviders) {
      for (const m of providerModels[p.id] ?? []) {
        extraModels.push(`${p.key}/${m}`);
      }
    }

    const payload: InstanceCreatePayload = {
      display_name: displayName.trim(),
      agent_type: agentType,
      team_id: teamId ?? undefined,
      cpu_request: cpuRequest,
      cpu_limit: cpuLimit,
      memory_request: memoryRequest,
      memory_limit: memoryLimit,
      storage_homebrew: storageHomebrew,
      storage_home: storageHome,
      brave_api_key: braveKey || null,
      search_provider: searchProvider || undefined,
      container_image: containerImage.trim() || null,
      vnc_resolution: vncResolution || null,
      timezone: timezone || null,
      user_agent: userAgent || null,
      virtual_authenticator: virtualAuthenticator,
      proxy_mode: proxyMode,
    };
    if (proxyMode === "custom") {
      payload.proxy_url = proxyUrl.trim();
    }

    if (browserImage) {
      payload.browser_image = browserImage;
    }

    if (enabledProviders.length > 0) {
      payload.enabled_providers = enabledProviders;
    }
    if (extraModels.length > 0) {
      payload.models = { disabled: [], extra: extraModels };
    }
    if (defaultModel) {
      payload.default_model = defaultModel;
    }
    if (Object.keys(envVars).length > 0) {
      payload.env_vars_set = envVars;
    }
    if (secretGrants.length > 0) {
      payload.secret_grants = secretGrants;
    }
    // OpenConnector opt-ins: admin only (matches the backend's own gate) and
    // only meaningful while the managed connector is enabled in Settings.
    // Omitted (rather than sent as false) so a non-admin's create request
    // never risks the 403 CreateInstance returns for a non-admin trying to
    // set either flag.
    if (isAdmin && connectorAvailable) {
      if (connectorMcpEnabled) {
        payload.connector_mcp_enabled = true;
      }
      if (connectorAdminAccessEnabled) {
        payload.connector_admin_access_enabled = true;
      }
    }
    if (slackEnabled) {
      payload.slack = {
        enabled: true,
        channels: slackChannels.filter((c) => c.id.trim() !== ""),
        dm_policy: slackDmPolicy || undefined,
        dm_allow_from: slackDmAllowFrom.filter((u) => u.trim() !== ""),
        allow_bots: slackAllowBots || undefined,
        bot_token: slackBotToken.trim() || undefined,
        app_token: slackAppToken.trim() || undefined,
      };
    }
    if (discordEnabled) {
      payload.discord = {
        enabled: true,
        channels: discordChannels.filter((c) => c.guild_id.trim() !== ""),
        dm_policy: discordDmPolicy || undefined,
        dm_allow_from: discordDmAllowFrom.filter((u) => u.trim() !== ""),
        allow_bots: discordAllowBots || undefined,
        bot_token: discordBotToken.trim() || undefined,
      };
    }

    // Placement overrides: only meaningful (and only accepted by the backend)
    // for admins on the Kubernetes backend. Omitting them entirely for
    // everyone else lets the backend's own resolvePlacementDefaults apply,
    // rather than risking a 403 on the whole create request.
    if (isAdmin && isKubernetes && placementSeeded) {
      payload.pod_annotations = podAnnotations;
      payload.node_selector = nodeSelector;
      payload.tolerations = tolerations;
      payload.affinity = affinity;
      payload.service_account_annotations = serviceAccountAnnotations;
      payload.ports = ports;
    }

    return payload;
  };

  const hasModelsSelected = Object.values(providerModels).some((m) => m.length > 0);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    if (!displayName.trim() || customImageMissing) return;
    if (!hasModelsSelected) {
      setShowNoModelsWarning(true);
      return;
    }
    const payload = buildPayload();
    if (payload) onSubmit(payload);
  };

  const handleConfirmNoModels = () => {
    setShowNoModelsWarning(false);
    const payload = buildPayload();
    if (payload) onSubmit(payload);
  };

  return (
    <form onSubmit={handleSubmit} className="space-y-8 pb-24">
      {/* Agent */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-4">Agent</h3>
        <div className="space-y-4">
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Team *
            </label>
            {teams.length <= 1 ? (
              <div className="w-full px-3 py-1.5 border border-gray-200 bg-gray-50 rounded-md text-sm text-gray-700">
                {teams[0]?.name ?? "—"}
              </div>
            ) : (
              <select
                value={teamId ?? ""}
                onChange={(e) => onTeamIdChange(Number(e.target.value))}
                required
                className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm bg-white focus:outline-none focus:ring-2 focus:ring-blue-500"
              >
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            )}
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Display Name *
            </label>
            <input
              data-testid="display-name-input"
              type="text"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="e.g., Bot Alpha"
              required
              autoFocus
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Agent Type
            </label>
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
              {pickerTypes.map((t) => {
                const selected = agentType === t.type;
                return (
                  <button
                    key={t.type}
                    type="button"
                    aria-pressed={selected}
                    data-testid={`agent-type-${t.type}`}
                    onClick={() => selectAgentType(t.type)}
                    className={`flex flex-col items-center gap-2 px-3 py-4 border rounded-lg bg-white transition-colors focus:outline-none focus:ring-2 focus:ring-blue-500 ${
                      selected
                        ? "border-blue-500 ring-1 ring-blue-500"
                        : "border-gray-200 hover:border-gray-300"
                    }`}
                  >
                    <AgentTypeIcon agentType={t.type} className="w-12 h-12" />
                    <span className={`text-sm font-medium ${selected ? "text-blue-700" : "text-gray-700"}`}>
                      {t.display_name}
                    </span>
                  </button>
                );
              })}
            </div>
          </div>
          {agentType === "custom" && (
            <div>
              <label className="block text-xs text-gray-500 mb-1">
                Agent Image *
              </label>
              <input
                type="text"
                value={containerImage}
                onChange={(e) => setContainerImage(e.target.value)}
                placeholder="e.g., myregistry/my-agent:latest"
                required
                className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
              />
            </div>
          )}
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Timezone Override
            </label>
            <input
              type="text"
              value={timezone}
              onChange={(e) => setTimezone(e.target.value)}
              placeholder={settings?.default_timezone ?? "America/New_York"}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
        </div>
      </div>

      {/* Enabled Models */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Enabled Models</h3>
        <p className="text-xs text-gray-500 mb-4">
          Pick among available model(s) for the agent.
        </p>

        {allProviders.length === 0 ? (
          <p className="text-sm text-gray-400 italic">
            No providers configured. Add providers in Settings → Model API Keys first.
          </p>
        ) : (
          <ProviderModelSelector
            providers={allProviders}
            catalogDetailMap={catalogDetailMap}
            enabledProviders={enabledProviders}
            providerModels={providerModels}
            defaultModel={defaultModel}
            onUpdate={(newEnabled, newModels, newDefault) => {
              setEnabledProviders(newEnabled);
              setProviderModels(newModels);
              setDefaultModel(newDefault);
            }}
          />
        )}

        {/* Brave key */}
        <div className="pt-4 mt-4 border-t border-gray-200">
          <label className="block text-xs text-gray-500 mb-1">
            Web Search Provider
          </label>
          <select
            value={searchProvider}
            onChange={(e) => setSearchProvider(e.target.value as "" | "brave")}
            className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
          >
            <option value="">Inherit global default</option>
            <option value="brave">Brave Search</option>
          </select>
          <label className="block text-xs text-gray-500 mt-3 mb-1">
            Brave API Key (web search)
          </label>
          <input
            type="password"
            value={braveKey}
            onChange={(e) => setBraveKey(e.target.value)}
            placeholder="Leave empty to use global key"
            className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
          />
        </div>
      </div>

      {/* Container */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-4">Container</h3>
        <div className="space-y-4">
          <div className="grid grid-cols-2 gap-4">
            {[
              { label: "CPU Request", value: cpuRequest, set: setCpuRequest },
              { label: "CPU Limit", value: cpuLimit, set: setCpuLimit },
              { label: "Memory Request", value: memoryRequest, set: setMemoryRequest },
              { label: "Memory Limit", value: memoryLimit, set: setMemoryLimit },
            ].map((field) => (
              <div key={field.label}>
                <label className="block text-xs text-gray-500 mb-1">
                  {field.label}
                </label>
                <input
                  type="text"
                  value={field.value}
                  onChange={(e) => field.set(e.target.value)}
                  className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
              </div>
            ))}
          </div>
          <div className="grid grid-cols-2 gap-4">
            {[
              { label: "Homebrew Storage", value: storageHomebrew, set: setStorageHomebrew },
              { label: "Home Storage", value: storageHome, set: setStorageHome },
            ].map((field) => (
              <div key={field.label}>
                <label className="block text-xs text-gray-500 mb-1">
                  {field.label}
                </label>
                <input
                  type="text"
                  value={field.value}
                  onChange={(e) => field.set(e.target.value)}
                  className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
              </div>
            ))}
          </div>
        </div>
      </div>

      {/* Environment Variables */}
      <EnvVarsEditor
        inline
        values={{}}
        title="Environment Variables"
        description="Applied to both the agent container and the browser pod. Per-agent values override globals with the same name. Values are encrypted at rest."
        onChange={setEnvVars}
      />

      {/* OpenBao secret grants (optional; only shown when the managed OpenBao deployment is enabled in Settings) */}
      {openbaoAvailable && (
        <SecretGrantsEditor
          inline
          availableSets={openbaoSharedSets}
          grants={[]}
          onChange={setSecretGrants}
        />
      )}

      {/* OpenConnector access (admin only; only shown when the managed connector is enabled in Settings). Both opt-ins are off by default -- enabling the connector globally no longer grants every agent access automatically. */}
      {isAdmin && connectorAvailable && (
        <div className="bg-white rounded-lg border border-gray-200 p-6">
          <h3 className="text-sm font-medium text-gray-900 mb-1">OpenConnector access</h3>
          <p className="text-xs text-gray-500 mb-4">
            Off by default. Enabling the managed connector in Settings no longer gives every agent
            access on its own -- opt this agent in explicitly below.
          </p>
          <div className="space-y-3">
            <label className="flex items-start gap-2 cursor-pointer select-none">
              <input
                type="checkbox"
                checked={connectorMcpEnabled}
                onChange={(e) => setConnectorMcpEnabled(e.target.checked)}
                className="mt-0.5"
              />
              <span className="text-sm text-gray-700">
                Enable OpenConnector MCP access
                <span className="block text-xs text-gray-500">
                  Mints a scoped runtime token for this agent and registers it as an MCP server
                  (mcp.servers.open-connector) so the agent can call OpenConnector actions as
                  tools.
                </span>
              </span>
            </label>
            <label className="flex items-start gap-2 cursor-pointer select-none">
              <input
                type="checkbox"
                checked={connectorAdminAccessEnabled}
                onChange={(e) => setConnectorAdminAccessEnabled(e.target.checked)}
                className="mt-0.5"
              />
              <span className="text-sm text-gray-700">
                Grant OpenConnector admin access
                <span className="block text-xs text-gray-500">
                  Injects the shared connector's own admin token into this agent's environment, so
                  it can make admin-level requests (e.g. manage its own runtime token). A much
                  bigger grant than MCP access above -- independent opt-in.
                </span>
              </span>
            </label>
          </div>
        </div>
      )}

      {/* Slack */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Slack</h3>
        <p className="text-xs text-gray-500 mb-4">
          Optionally connect this agent to a Slack workspace via a Socket Mode app, so it's
          reachable in Slack from first boot. Tokens are stored encrypted. Can be changed later
          in the agent's settings.
        </p>
        <div className="space-y-4">
          <label className="flex items-start gap-2 cursor-pointer select-none">
            <input
              type="checkbox"
              checked={slackEnabled}
              onChange={(e) => setSlackEnabled(e.target.checked)}
              className="mt-0.5 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
            />
            <span>
              <span className="block text-sm text-gray-900">Enable Slack</span>
              <span className="block text-xs text-gray-500">
                The agent joins Slack at startup and responds in the allowed channels below.
              </span>
            </span>
          </label>
          {slackEnabled && (
            <>
              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="block text-xs text-gray-500 mb-1">Bot token</label>
                  <input
                    type="password"
                    autoComplete="off"
                    value={slackBotToken}
                    onChange={(e) => setSlackBotToken(e.target.value)}
                    placeholder="xoxb-…"
                    className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                  />
                </div>
                <div>
                  <label className="block text-xs text-gray-500 mb-1">App token</label>
                  <input
                    type="password"
                    autoComplete="off"
                    value={slackAppToken}
                    onChange={(e) => setSlackAppToken(e.target.value)}
                    placeholder="xapp-…"
                    className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                  />
                </div>
              </div>
              {(!slackBotToken.trim() || !slackAppToken.trim()) && (
                <p className="text-xs text-amber-700">
                  Both tokens are required for the agent to connect — unless they're provided as
                  SLACK_BOT_TOKEN / SLACK_APP_TOKEN env vars (global or per-agent).
                </p>
              )}
              <SlackChannelsEditor channels={slackChannels} onChange={setSlackChannels} />
              <SlackDMPolicySelect
                value={slackDmPolicy}
                onChange={setSlackDmPolicy}
                allowFrom={slackDmAllowFrom}
                onAllowFromChange={setSlackDmAllowFrom}
              />
              <SlackAllowBotsSelect value={slackAllowBots} onChange={setSlackAllowBots} />
            </>
          )}
        </div>
      </div>

      {/* Discord */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Discord</h3>
        <p className="text-xs text-gray-500 mb-4">
          Optionally connect this agent to Discord with a bot token, so it's reachable on Discord
          from first boot. The token is stored encrypted. Can be changed later in the agent's
          settings.
        </p>
        <div className="space-y-4">
          <label className="flex items-start gap-2 cursor-pointer select-none">
            <input
              type="checkbox"
              checked={discordEnabled}
              onChange={(e) => setDiscordEnabled(e.target.checked)}
              className="mt-0.5 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
            />
            <span>
              <span className="block text-sm text-gray-900">Enable Discord</span>
              <span className="block text-xs text-gray-500">
                The agent joins Discord at startup and responds in the allowed servers below.
              </span>
            </span>
          </label>
          {discordEnabled && (
            <>
              <div>
                <label className="block text-xs text-gray-500 mb-1">Bot token</label>
                <input
                  type="password"
                  autoComplete="off"
                  value={discordBotToken}
                  onChange={(e) => setDiscordBotToken(e.target.value)}
                  placeholder="Bot token from the Developer Portal"
                  className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
              </div>
              {!discordBotToken.trim() && (
                <p className="text-xs text-amber-700">
                  A bot token is required for the agent to connect — unless it's provided as a
                  DISCORD_BOT_TOKEN env var (global or per-agent). The bot's Message Content
                  Intent must be enabled in the Discord Developer Portal.
                </p>
              )}
              <DiscordChannelsEditor channels={discordChannels} onChange={setDiscordChannels} />
              <DiscordDMPolicySelect
                value={discordDmPolicy}
                onChange={setDiscordDmPolicy}
                allowFrom={discordDmAllowFrom}
                onAllowFromChange={setDiscordDmAllowFrom}
              />
              <DiscordAllowBotsSelect value={discordAllowBots} onChange={setDiscordAllowBots} />
            </>
          )}
        </div>
      </div>

      {/* Browser */}
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Browser</h3>
        <p className="text-xs text-gray-500 mb-4">
          Overrides for the on-demand browser launched for this instance.
        </p>
        <div className="space-y-4">
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Browser Image Override
            </label>
            <input
              type="text"
              value={browserImage}
              onChange={(e) => setBrowserImage(e.target.value)}
              placeholder={settings?.default_browser_image ?? "claworc/chromium-browser:latest"}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 disabled:bg-gray-50 disabled:text-gray-400"
            />
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              Resolution Override
            </label>
            <input
              type="text"
              value={vncResolution}
              onChange={(e) => setVncResolution(e.target.value)}
              placeholder={settings?.default_vnc_resolution ?? "1920x1080"}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">
              User-Agent Override
            </label>
            <input
              type="text"
              value={userAgent}
              onChange={(e) => setUserAgent(e.target.value)}
              placeholder={settings?.default_user_agent || "Browser default"}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div>
            <label htmlFor="agent-virtual-authenticator" className="block text-xs text-gray-500 mb-1">
              Virtual Passkey Device
            </label>
            <select
              id="agent-virtual-authenticator"
              value={virtualAuthenticator}
              onChange={(e) => setVirtualAuthenticator(e.target.value as VirtualAuthenticator)}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 bg-white"
            >
              {VIRTUAL_AUTHENTICATOR_OPTIONS.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
            <p className="text-xs text-gray-400 mt-1">{VIRTUAL_AUTHENTICATOR_HINT}</p>
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">Proxy</label>
            <div className="flex gap-2">
              <select
                value={proxyMode}
                onChange={(e) => setProxyMode(e.target.value as ProxyMode)}
                className="px-2 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 shrink-0"
              >
                <option value="inherit">Default{settings?.default_proxy_url ? "" : " (none)"}</option>
                <option value="custom">Custom</option>
                <option value="off">Off</option>
              </select>
              {proxyMode === "custom" && (
                <input
                  type="text"
                  value={proxyUrl}
                  onChange={(e) => setProxyUrl(e.target.value)}
                  placeholder="http://user:pass@proxy.example.com:8080"
                  autoComplete="off"
                  spellCheck={false}
                  className="flex-1 min-w-0 px-3 py-1.5 border border-gray-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
              )}
            </div>
            <p className="mt-1 text-xs text-gray-500">Routes the browser and outbound HTTP through a proxy (http, https or socks5).</p>
          </div>
        </div>
      </div>

      {/* Advanced (admin + K8s only): ports, annotations (pod + service
          account), node placement. Collapsed by default - these are rarely
          touched at creation time and the agent/global settings pages keep
          them uncollapsed, this is just the create form. */}
      {isAdmin && isKubernetes && settings && (
        <div>
          <button
            type="button"
            onClick={() => setShowAdvanced((v) => !v)}
            className="flex items-center gap-1.5 text-sm font-medium text-gray-700 hover:text-gray-900"
          >
            {showAdvanced ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
            Advanced
          </button>

          {showAdvanced && (
            <div className="mt-4 space-y-8">
              <PortsEditor
                values={ports}
                title="Ports"
                description="Additional TCP ports exposed by the pod and published via a ClusterIP Service of the same name. Leave empty for the common SSH-only case (no Service)."
                inline
                onChange={setPorts}
              />

              <div className="bg-white rounded-lg border border-gray-200 p-6 space-y-6">
                <h3 className="text-sm font-medium text-gray-900">Annotations</h3>

                <SimpleKVEditor
                  values={podAnnotations}
                  title="Pod Annotations"
                  description="Metadata annotations applied to the pod template. Useful for tools like Karpenter, Datadog, or custom controllers."
                  inline
                  onChange={setPodAnnotations}
                  keyPlaceholder="karpenter.sh/do-not-disrupt"
                  valuePlaceholder="true"
                />

                <SimpleKVEditor
                  values={serviceAccountAnnotations}
                  title="Service Account Annotations"
                  description="Annotations on the dedicated ServiceAccount claworc creates for this instance (e.g. for external secret-store auth methods keyed off SA identity). Leave empty to run under the namespace's default ServiceAccount."
                  inline
                  onChange={setServiceAccountAnnotations}
                  keyPlaceholder="vault.hashicorp.com/role"
                  valuePlaceholder="my-app"
                />
              </div>

              <div className="bg-white rounded-lg border border-gray-200 p-6 space-y-6">
                <h3 className="text-sm font-medium text-gray-900">Node Placement</h3>

                <SimpleKVEditor
                  values={nodeSelector}
                  title="Node Selector"
                  description="Schedule this pod only on nodes matching all these labels."
                  inline
                  onChange={setNodeSelector}
                  keyPlaceholder="kubernetes.io/hostname"
                  valuePlaceholder="worker-1"
                />

                <TolerationsEditor
                  values={tolerations}
                  title="Tolerations"
                  description="Tolerations for this pod. Appended after any global default tolerations."
                  inline
                  onChange={setTolerations}
                />

                <AffinityEditor
                  value={affinity}
                  title="Affinity (JSON)"
                  description="Raw K8s affinity spec — nodeAffinity, podAffinity, podAntiAffinity."
                  inline
                  onChange={setAffinity}
                />
              </div>
            </div>
          )}
        </div>
      )}

      <StickyActionBar visible={!!displayName.trim()}>
        <button
          type="button"
          onClick={onCancel}
          className="px-4 py-2 text-sm font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50"
        >
          Cancel
        </button>
        <button
          data-testid="create-instance-button"
          type="submit"
          disabled={loading || !displayName.trim() || customImageMissing}
          className="px-4 py-2 text-sm font-medium text-white bg-blue-600 rounded-md hover:bg-blue-700 disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {loading ? "Creating..." : "Create"}
        </button>
      </StickyActionBar>

      {showNoModelsWarning && (
        <ConfirmDialog
          title="No models selected"
          message="You haven't selected any models for this instance. The agent won't be able to run until models are configured. Continue anyway?"
          confirmLabel="Continue"
          onConfirm={handleConfirmNoModels}
          onCancel={() => setShowNoModelsWarning(false)}
        />
      )}
    </form>
  );
}
