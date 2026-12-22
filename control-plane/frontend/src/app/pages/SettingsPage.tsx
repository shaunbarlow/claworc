import { useEffect, useState } from "react";
import { Link, useLocation } from "react-router-dom";
import {
  AlertTriangle,
  Eye,
  EyeOff,
  Key,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
} from "lucide-react";
import ProviderIcon from "@common/components/ProviderIcon";
import ProviderModal from "@common/components/ProviderModal";
import ConfirmDialog from "@common/components/ConfirmDialog";
import EnvVarsEditor from "@common/components/EnvVarsEditor";
import SimpleKVEditor from "@common/components/SimpleKVEditor";
import TolerationsEditor from "@common/components/TolerationsEditor";
import AffinityEditor from "@common/components/AffinityEditor";
import PortsEditor from "@common/components/PortsEditor";
import MemorySettingsEditor from "@common/components/MemorySettingsEditor";
import ContextEngineSettingsEditor from "@common/components/ContextEngineSettingsEditor";
import { useHealth } from "@common/hooks/useHealth";
import { useConnectorStatus } from "@common/hooks/useConnectorStatus";
import {
  useOpenbaoStatus,
  useSharedSecretSets,
  useCreateSharedSecretSet,
  useDeleteSharedSecretSet,
  useResetOpenbaoTokens,
} from "@common/hooks/useOpenbao";
import StickyActionBar from "@common/components/StickyActionBar";
import Page from "@common/components/Page";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useSettings, useUpdateSettings } from "@common/hooks/useSettings";
import { useProviders, useCatalogIconMap } from "@common/hooks/useProviders";
import { fetchSSHFingerprint, rotateSSHKey, selfUpdateControlPlane } from "@common/api/ssh";
import { updateConnectorImage } from "@common/api/connector";
import { syncAllProviders } from "@common/api/llm";
import { testComposioKey } from "@common/api/settings";
import { successToast, errorToast } from "@common/utils/toast";
import { validateResourceQuantities } from "@common/utils/resourceValidation";
import type { LLMProvider } from "@common/types/instance";
import type { Settings, SettingsUpdatePayload } from "@common/types/settings";

type TabKey = "api-keys" | "environment" | "misc";
const TAB_KEYS: TabKey[] = ["api-keys", "environment", "misc"];

function isTabKey(v: string | null): v is TabKey {
  return !!v && (TAB_KEYS as string[]).includes(v);
}

// formatExpiresIn formats a duration in milliseconds as e.g. "2 days",
// "3 hours 54 minutes", "3 minutes", or "less than a minute" / "expired".
function formatExpiresIn(ms: number): string {
  if (ms <= 0) return "expired";
  const totalMin = Math.floor(ms / 60000);
  if (totalMin < 1) return "less than a minute";
  const days = Math.floor(totalMin / (60 * 24));
  const hours = Math.floor((totalMin % (60 * 24)) / 60);
  const minutes = totalMin % 60;
  if (days >= 1) return `${days} ${days === 1 ? "day" : "days"}`;
  if (hours >= 1) {
    if (minutes === 0) return `${hours} ${hours === 1 ? "hour" : "hours"}`;
    return `${hours} ${hours === 1 ? "hour" : "hours"} ${minutes} ${minutes === 1 ? "minute" : "minutes"}`;
  }
  return `${minutes} ${minutes === 1 ? "minute" : "minutes"}`;
}

export default function SettingsPage() {
  const { data: settings, isLoading } = useSettings();
  const updateMutation = useUpdateSettings();
  const location = useLocation();

  const getTabFromHash = (): TabKey => {
    const hash = location.hash.slice(1);
    return isTabKey(hash) ? hash : "api-keys";
  };

  const [activeTab, setActiveTab] = useState<TabKey>(getTabFromHash());

  useEffect(() => {
    setActiveTab(getTabFromHash());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [location.hash]);

  // When the hash names a section (not a tab), scroll it into view once the
  // selected tab's content has rendered. Used by deep links like
  // /settings#composio-api-key.
  useEffect(() => {
    const anchor = location.hash.slice(1);
    if (!anchor || isTabKey(anchor) || isLoading) return;
    const t = window.setTimeout(() => {
      document
        .getElementById(anchor)
        ?.scrollIntoView({ behavior: "smooth", block: "start" });
    }, 50);
    return () => window.clearTimeout(t);
  }, [location.hash, isLoading, activeTab]);

  // Deferred-save state shared across tabs.
  const [pendingBraveKey, setPendingBraveKey] = useState<string | null>(null);
  const [pendingComposioKey, setPendingComposioKey] = useState<string | null>(
    null,
  );
  const [resources, setResources] = useState<Record<string, string>>({});
  // Per-agent-type default images (non-OpenClaw). null = untouched.
  const [pendingAgentImages, setPendingAgentImages] = useState<Record<string, string> | null>(null);
  const [pendingAnalyticsConsent, setPendingAnalyticsConsent] = useState<
    "opt_in" | "opt_out" | null
  >(null);
  const [resetKey, setResetKey] = useState(0);

  if (isLoading || !settings) {
    return <div className="text-center py-12 text-gray-500">Loading...</div>;
  }

  const effective = (key: string): string => {
    if (key in resources) return resources[key] ?? "";
    const v = (settings as unknown as Record<string, unknown>)[key];
    return typeof v === "string" ? v : "";
  };
  const resourceErrors = validateResourceQuantities({
    cpu_request: effective("default_cpu_request"),
    cpu_limit: effective("default_cpu_limit"),
    memory_request: effective("default_memory_request"),
    memory_limit: effective("default_memory_limit"),
    storage_home: effective("default_storage_home"),
    storage_homebrew: effective("default_storage_homebrew"),
  });
  const resourcesValid = Object.keys(resourceErrors).length === 0;

  const hasChanges =
    pendingBraveKey !== null ||
    pendingComposioKey !== null ||
    Object.keys(resources).length > 0 ||
    pendingAgentImages !== null ||
    pendingAnalyticsConsent !== null;
  const stickyVisible =
    (activeTab === "api-keys" ||
      activeTab === "environment" ||
      activeTab === "misc") &&
    hasChanges;

  const handleSave = () => {
    if (!resourcesValid) return;
    const payload: SettingsUpdatePayload = { ...resources };
    if (pendingBraveKey !== null) payload.brave_api_key = pendingBraveKey;
    if (pendingAgentImages !== null)
      payload.default_agent_images = { ...(settings.default_agent_images ?? {}), ...pendingAgentImages };
    if (pendingComposioKey !== null)
      payload.composio_api_key = pendingComposioKey;
    if (pendingAnalyticsConsent !== null)
      payload.analytics_consent = pendingAnalyticsConsent;

    updateMutation.mutate(payload, {
      onSuccess: () => {
        setPendingBraveKey(null);
        setPendingComposioKey(null);
        setResources({});
        setPendingAgentImages(null);
        setPendingAnalyticsConsent(null);
      },
    });
  };

  const handleReset = () => {
    setPendingBraveKey(null);
    setPendingComposioKey(null);
    setResources({});
    setPendingAgentImages(null);
    setPendingAnalyticsConsent(null);
    setResetKey((k) => k + 1);
  };

  // Env var changes save independently of the rest of the page so the editor
  // has its own Save button inside the card (see EnvVarsEditor). Per-instance
  // restart progress surfaces via TaskToasts (task type `instance.restart`).
  const handleSaveEnvVars = async (delta: {
    set: Record<string, string>;
    unset: string[];
  }) => {
    const payload: SettingsUpdatePayload = {};
    if (Object.keys(delta.set).length > 0) payload.env_vars_set = delta.set;
    if (delta.unset.length > 0) payload.env_vars_unset = delta.unset;
    await updateMutation.mutateAsync(payload);
  };

  return (
    <Page title="Settings" stickyBarSpace>
      <div className="border-b border-gray-200 mb-6 flex gap-6">
        <TabButton active={activeTab === "api-keys"} hash="api-keys">
          API Keys
        </TabButton>
        <TabButton active={activeTab === "environment"} hash="environment">
          Environment
        </TabButton>
        <TabButton active={activeTab === "misc"} hash="misc">
          Misc
        </TabButton>
      </div>

      <div>
        {activeTab === "api-keys" && (
          <ApiKeysTab
            settings={settings}
            pendingBraveKey={pendingBraveKey}
            setPendingBraveKey={setPendingBraveKey}
            pendingComposioKey={pendingComposioKey}
            setPendingComposioKey={setPendingComposioKey}
          />
        )}
        {activeTab === "environment" && (
          <EnvironmentTab
            settings={settings}
            resetKey={resetKey}
            resources={resources}
            setResources={setResources}
            setPendingAgentImages={setPendingAgentImages}
            resourceErrors={resourceErrors}
            handleSaveEnvVars={handleSaveEnvVars}
            isSaving={updateMutation.isPending}
          />
        )}
        {activeTab === "misc" && (
          <MiscTab
            settings={settings}
            pendingAnalyticsConsent={pendingAnalyticsConsent}
            setPendingAnalyticsConsent={setPendingAnalyticsConsent}
          />
        )}
      </div>

      <StickyActionBar visible={stickyVisible}>
        <button
          type="button"
          onClick={handleReset}
          disabled={updateMutation.isPending}
          className="px-4 py-2 text-sm font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
        >
          Reset
        </button>
        <button
          onClick={handleSave}
          disabled={updateMutation.isPending || !hasChanges || !resourcesValid}
          className="px-4 py-2 text-sm font-medium text-white bg-blue-600 rounded-md hover:bg-blue-700 disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {updateMutation.isPending ? "Saving..." : "Save"}
        </button>
      </StickyActionBar>
    </Page>
  );
}

function TabButton({
  active,
  hash,
  children,
}: {
  active: boolean;
  hash: string;
  children: React.ReactNode;
}) {
  return (
    <Link
      to={{ hash }}
      replace
      className={`-mb-px py-2 text-sm border-b-2 ${
        active
          ? "border-blue-600 text-blue-700 font-medium"
          : "border-transparent text-gray-500 hover:text-gray-700"
      }`}
    >
      {children}
    </Link>
  );
}

// ---------- API Keys tab ----------

function ApiKeysTab({
  settings,
  pendingBraveKey,
  setPendingBraveKey,
  pendingComposioKey,
  setPendingComposioKey,
}: {
  settings: Settings;
  pendingBraveKey: string | null;
  setPendingBraveKey: (v: string | null) => void;
  pendingComposioKey: string | null;
  setPendingComposioKey: (v: string | null) => void;
}) {
  const queryClient = useQueryClient();
  const { data: providers = [] } = useProviders();
  const catalogIconMap = useCatalogIconMap();

  const [modalOpen, setModalOpen] = useState(false);
  const [modalMode, setModalMode] = useState<"create" | "edit">("create");
  const [modalProvider, setModalProvider] = useState<LLMProvider | null>(null);
  const [editingBrave, setEditingBrave] = useState(false);
  const [braveValue, setBraveValue] = useState("");
  const [showBrave, setShowBrave] = useState(false);
  const [editingComposio, setEditingComposio] = useState(false);
  const [composioValue, setComposioValue] = useState("");
  const [showComposio, setShowComposio] = useState(false);
  const [expandedModels, setExpandedModels] = useState<Set<number>>(new Set());
  const toggleExpandedModels = (id: number) => {
    setExpandedModels((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const syncMutation = useMutation({
    mutationFn: syncAllProviders,
    onSuccess: () => {
      successToast("Catalog synced");
      queryClient.invalidateQueries({ queryKey: ["llm-providers"] });
    },
    onError: (err) => errorToast("Sync failed", err),
  });

  const updateSearchProviderMutation = useUpdateSettings();
  // Probes every Composio permission Claworc needs. The endpoint always answers
  // 200 — the verdict is in the body — so the branching lives in onSuccess.
  const composioTestMutation = useMutation({
    mutationFn: testComposioKey,
    onSuccess: (result) => {
      if (result.ok) {
        successToast("Composio API key is valid", "All required permissions granted");
        return;
      }
      if (result.invalid_key) {
        errorToast("Composio API key is invalid", result.error || "Composio rejected the key");
        return;
      }
      const missing = result.checks.filter((c) => !c.ok).map((c) => c.label);
      if (missing.length > 0) {
        errorToast(
          missing.length === 1
            ? "Missing Composio permission"
            : `Missing ${missing.length} Composio permissions`,
          missing.join(", "),
        );
        return;
      }
      errorToast("Composio key test failed", result.error);
    },
    onError: (err) => errorToast("Composio key test failed", err),
  });

  const openCreateModal = () => {
    setModalMode("create");
    setModalProvider(null);
    setModalOpen(true);
  };
  const openEditModal = (p: LLMProvider) => {
    setModalMode("edit");
    setModalProvider(p);
    setModalOpen(true);
  };

  return (
    <div className="space-y-8 max-w-2xl">
      <div className="flex items-center gap-2 px-3 py-2 bg-amber-50 border border-amber-200 rounded-md text-sm text-amber-800">
        <AlertTriangle size={16} className="shrink-0" />
        Changing global API keys will update all instances that don't have overrides.
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-4">
          <h3 className="text-sm font-medium text-gray-900">Model API Keys</h3>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => syncMutation.mutate()}
              disabled={syncMutation.isPending}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
            >
              <RefreshCw size={12} className={syncMutation.isPending ? "animate-spin" : ""} />
              {syncMutation.isPending ? "Syncing..." : "Sync Models"}
            </button>
            <button
              type="button"
              onClick={openCreateModal}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50"
            >
              <Plus size={12} />
              Add Provider
            </button>
          </div>
        </div>

        {providers.length === 0 ? (
          <p className="text-sm text-gray-400 italic">No providers configured.</p>
        ) : (
          <div className="divide-y divide-gray-100">
            {providers.map((p) => {
              const isOAuth = p.api_type === "openai-codex-responses";
              const apiKeyDisplay = p.masked_api_key || "not set";
              const oauthDisplay = isOAuth
                ? p.oauth_connected && p.oauth_expires_at
                  ? `Expires in ${formatExpiresIn(p.oauth_expires_at - Date.now())}`
                  : "ChatGPT account not linked"
                : null;
              const displayModels = p.models || [];
              return (
                <div key={p.id}>
                  <div className="flex items-center py-3 -mx-2 px-2 rounded transition-colors">
                    <div className="min-w-0 flex-1 flex items-center gap-3">
                      <div className="shrink-0 w-6 h-6 flex items-center justify-center">
                        {p.provider ? (
                          <ProviderIcon provider={catalogIconMap[p.provider] ?? p.provider} size={22} />
                        ) : (
                          <span className="w-6 h-6 rounded-full bg-gray-100 flex items-center justify-center text-xs font-medium text-gray-500">
                            {(p.name[0] ?? "?").toUpperCase()}
                          </span>
                        )}
                      </div>
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2">
                          <span className="text-sm font-medium text-gray-900">{p.name}</span>
                          <span className="text-xs font-mono text-gray-400 bg-gray-100 px-1.5 py-0.5 rounded">{p.key}</span>
                        </div>
                        <p className="text-xs font-mono text-gray-500 mt-0.5 truncate">{p.base_url}</p>
                        {isOAuth ? (
                          <p className="text-xs text-gray-400 mt-0.5">{oauthDisplay}</p>
                        ) : (
                          <p className="text-xs text-gray-400 mt-0.5">
                            API key: <span className="font-mono">{apiKeyDisplay}</span>
                          </p>
                        )}
                      </div>
                    </div>
                    <button
                      type="button"
                      onClick={() => openEditModal(p)}
                      className="shrink-0 ml-2 p-1 text-gray-400 hover:text-gray-600 rounded"
                      title="Edit provider"
                    >
                      <Pencil size={14} />
                    </button>
                  </div>
                  <div className="pb-3 px-2">
                    {displayModels.length === 0 ? (
                      <p className="text-xs text-gray-400 italic">No models available.</p>
                    ) : (() => {
                      const isExpanded = expandedModels.has(p.id);
                      const collapsible = displayModels.length > 10;
                      return (
                        <>
                          <div
                            className={`flex flex-wrap gap-1 ${collapsible && !isExpanded ? "max-h-[4.75rem] overflow-hidden" : ""}`}
                          >
                            {displayModels.map((m) => (
                              <span key={m.id} className="inline-flex items-center gap-1 font-mono text-xs bg-gray-100 text-gray-600 px-1.5 py-0.5 rounded">
                                {m.id}
                                {m.input?.includes("image") && <Eye size={10} />}
                              </span>
                            ))}
                          </div>
                          {collapsible && (
                            <button
                              type="button"
                              onClick={() => toggleExpandedModels(p.id)}
                              className="mt-1 text-xs text-blue-600 hover:text-blue-800"
                            >
                              {isExpanded ? "Show less" : `... show all (${displayModels.length})`}
                            </button>
                          )}
                        </>
                      );
                    })()}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-4">Web Search</h3>
        <div className="mb-4">
          <label className="block text-xs text-gray-500 mb-1">Default Provider</label>
          <select
            value={settings.default_search_provider}
            onChange={(e) => {
              const v = e.target.value as "" | "brave";
              updateSearchProviderMutation.mutate({ default_search_provider: v });
            }}
            disabled={updateSearchProviderMutation.isPending}
            className="w-full max-w-xs px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
          >
            <option value="">Auto (OpenClaw default)</option>
            <option value="brave">Brave Search</option>
          </select>
          <p className="mt-1 text-xs text-gray-400">
            Applies to agents without a per-agent override. "Auto" leaves OpenClaw's own provider detection alone.
          </p>
        </div>
        <h4 className="text-sm font-medium text-gray-900 mb-1">Brave API Key</h4>
        <p className="text-xs text-gray-500 mb-3">Used when the Brave provider is selected above (or per-agent).</p>
        {editingBrave ? (
          <div className="flex gap-2">
            <div className="relative flex-1">
              <input
                type={showBrave ? "text" : "password"}
                value={braveValue}
                onChange={(e) => {
                  setBraveValue(e.target.value);
                  setPendingBraveKey(e.target.value);
                }}
                className="w-full px-3 py-1.5 pr-10 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                placeholder="Enter Brave API key"
              />
              <button
                type="button"
                onClick={() => setShowBrave(!showBrave)}
                className="absolute right-2 top-1/2 -translate-y-1/2 text-gray-400 hover:text-gray-600"
              >
                {showBrave ? <EyeOff size={14} /> : <Eye size={14} />}
              </button>
            </div>
            <button
              type="button"
              onClick={() => {
                setEditingBrave(false);
                setBraveValue("");
                setPendingBraveKey(null);
              }}
              className="px-3 py-1.5 text-xs text-gray-600 border border-gray-300 rounded-md hover:bg-gray-50"
            >
              Cancel
            </button>
          </div>
        ) : (
          <div className="flex items-center gap-2">
            <span className="text-sm text-gray-500 font-mono">
              {pendingBraveKey !== null
                ? pendingBraveKey
                  ? "****" + pendingBraveKey.slice(-4)
                  : "(not set)"
                : settings.brave_api_key || "(not set)"}
            </span>
            <button
              type="button"
              onClick={() => setEditingBrave(true)}
              className="text-xs text-blue-600 hover:text-blue-800"
            >
              Change
            </button>
          </div>
        )}
      </div>

      <div
        id="composio-api-key"
        className="bg-white rounded-lg border border-gray-200 p-6"
      >
        <h3 className="text-sm font-medium text-gray-900 mb-4">
          Composio API Key
        </h3>
        <p className="text-xs text-gray-500 mb-3">
          Enables OAuth Connections (Gmail, Google Analytics, …) on agents. The
          key stays on the control plane and is never sent to agents.
        </p>
        {editingComposio ? (
          <div className="flex gap-2">
            <div className="relative flex-1">
              <input
                type={showComposio ? "text" : "password"}
                value={composioValue}
                onChange={(e) => {
                  setComposioValue(e.target.value);
                  setPendingComposioKey(e.target.value);
                }}
                className="w-full px-3 py-1.5 pr-10 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                placeholder="Enter Composio API key"
              />
              <button
                type="button"
                onClick={() => setShowComposio(!showComposio)}
                className="absolute right-2 top-1/2 -translate-y-1/2 text-gray-400 hover:text-gray-600"
              >
                {showComposio ? <EyeOff size={14} /> : <Eye size={14} />}
              </button>
            </div>
            <button
              type="button"
              onClick={() => composioTestMutation.mutate({ api_key: composioValue.trim() })}
              disabled={!composioValue.trim() || composioTestMutation.isPending}
              className="px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
              title="Check the key against Composio and verify it grants every permission Claworc needs"
            >
              {composioTestMutation.isPending ? "Testing..." : "Test"}
            </button>
            <button
              type="button"
              onClick={() => {
                setEditingComposio(false);
                setComposioValue("");
                setPendingComposioKey(null);
              }}
              className="px-3 py-1.5 text-xs text-gray-600 border border-gray-300 rounded-md hover:bg-gray-50"
            >
              Cancel
            </button>
          </div>
        ) : (
          <div className="flex items-center gap-2">
            <span className="text-sm text-gray-500 font-mono">
              {pendingComposioKey !== null
                ? pendingComposioKey
                  ? "****" + pendingComposioKey.slice(-4)
                  : "(not set)"
                : settings.composio_api_key || "(not set)"}
            </span>
            <button
              type="button"
              onClick={() => setEditingComposio(true)}
              className="text-xs text-blue-600 hover:text-blue-800"
            >
              Change
            </button>
          </div>
        )}
      </div>

      <ProviderModal
        open={modalOpen}
        mode={modalMode}
        provider={modalProvider ?? undefined}
        existingKeys={providers.map((p) => p.key)}
        onClose={() => setModalOpen(false)}
        onSaved={() => {}}
      />
    </div>
  );
}

// ---------- Environment tab ----------

function EnvironmentTab({
  settings,
  resetKey,
  resources,
  setResources,
  setPendingAgentImages,
  resourceErrors,
  handleSaveEnvVars,
  isSaving,
}: {
  settings: Settings;
  resetKey: number;
  resources: Record<string, string>;
  setResources: React.Dispatch<React.SetStateAction<Record<string, string>>>;
  setPendingAgentImages: React.Dispatch<React.SetStateAction<Record<string, string> | null>>;
  resourceErrors: ReturnType<typeof validateResourceQuantities>;
  handleSaveEnvVars: (delta: { set: Record<string, string>; unset: string[] }) => Promise<void>;
  isSaving: boolean;
}) {
  const { data: health } = useHealth();
  const isKubernetes = health?.orchestrator_backend === "kubernetes";
  const placementMutation = useUpdateSettings();

  const handleSaveGlobalPodAnnotations = async (next: Record<string, string>) => {
    await placementMutation.mutateAsync({ default_pod_annotations: next });
  };
  const handleSaveGlobalNodeSelector = async (next: Record<string, string>) => {
    await placementMutation.mutateAsync({ default_node_selector: next });
  };
  const handleSaveGlobalTolerations = async (next: import("@common/types/instance").Toleration[]) => {
    await placementMutation.mutateAsync({ default_tolerations: next });
  };
  const handleSaveGlobalAffinity = async (next: string) => {
    await placementMutation.mutateAsync({ default_affinity: next });
  };
  const handleSaveGlobalServiceAccountAnnotations = async (next: Record<string, string>) => {
    await placementMutation.mutateAsync({ default_service_account_annotations: next });
  };
  const handleSaveGlobalPorts = async (next: import("@common/types/instance").PortSpec[]) => {
    await placementMutation.mutateAsync({ default_ports: next });
  };
  const handleSaveMemoryDefaults = async (settings: import("@common/types/instance").MemorySettings) => {
    await placementMutation.mutateAsync({
      default_memory_settings: settings,
    });
  };
  const handleSaveContextEngineDefaults = async (
    engine: "" | "legacy" | "lossless-claw",
    losslessClaw: import("@common/types/instance").LosslessClawSettings,
    sessionReset: import("@common/types/instance").SessionResetSettings,
  ) => {
    await placementMutation.mutateAsync({
      default_context_engine: engine === "" ? "legacy" : engine,
      default_context_engine_settings: losslessClaw,
      default_session_reset: sessionReset,
    });
  };

  const resourceFields: {
    key: string;
    label: string;
    errorKey: "cpu_request" | "cpu_limit" | "memory_request" | "memory_limit" | "storage_home" | "storage_homebrew";
  }[] = [
    { key: "default_cpu_request", label: "CPU Request", errorKey: "cpu_request" },
    { key: "default_cpu_limit", label: "CPU Limit", errorKey: "cpu_limit" },
    { key: "default_memory_request", label: "Memory Request", errorKey: "memory_request" },
    { key: "default_memory_limit", label: "Memory Limit", errorKey: "memory_limit" },
    { key: "default_storage_homebrew", label: "Homebrew Storage", errorKey: "storage_homebrew" },
    { key: "default_storage_home", label: "Home Storage", errorKey: "storage_home" },
  ];

  void resources; // referenced via setResources only; reads come from settings + resources merge

  return (
    <div className="space-y-8 max-w-2xl">
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Agent Defaults</h3>
        <p className="text-xs text-gray-500 mb-4">
          Applied only when a new agent is created. Changing these values does not affect existing agents.
        </p>
        <div key={resetKey} className="space-y-4">
          <div>
            <label className="block text-xs text-gray-500 mb-1">OpenClaw Image</label>
            <input
              type="text"
              defaultValue={settings.default_agent_image ?? ""}
              onChange={(e) => setResources((r) => ({ ...r, default_agent_image: e.target.value }))}
              placeholder="claworc/openclaw:latest"
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          {[
            { type: "hermes", label: "Hermes Image", placeholder: "claworc/hermes:latest" },
            { type: "nanoclaw", label: "NanoClaw Image", placeholder: "claworc/nanoclaw:latest" },
            { type: "custom", label: "Custom Agent Image", placeholder: "Set per agent when empty" },
          ].map((f) => (
            <div key={f.type}>
              <label className="block text-xs text-gray-500 mb-1">{f.label}</label>
              <input
                type="text"
                defaultValue={settings.default_agent_images?.[f.type] ?? ""}
                onChange={(e) =>
                  setPendingAgentImages((m) => ({ ...(m ?? {}), [f.type]: e.target.value }))
                }
                placeholder={f.placeholder}
                className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
              />
            </div>
          ))}
          <div>
            <label className="block text-xs text-gray-500 mb-1">Timezone</label>
            <input
              type="text"
              defaultValue={settings.default_timezone ?? ""}
              onChange={(e) => setResources((r) => ({ ...r, default_timezone: e.target.value }))}
              placeholder="e.g., America/New_York"
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div className="grid grid-cols-2 gap-4">
            {resourceFields.map((field) => {
              const err = resourceErrors[field.errorKey];
              return (
                <div key={field.key}>
                  <label className="block text-xs text-gray-500 mb-1">{field.label}</label>
                  <input
                    type="text"
                    defaultValue={
                      (settings as unknown as Record<string, unknown>)[field.key] as string ?? ""
                    }
                    onChange={(e) => setResources((r) => ({ ...r, [field.key]: e.target.value }))}
                    className={`w-full px-3 py-1.5 border rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 ${err ? "border-red-300" : "border-gray-300"}`}
                  />
                  {err && <p className="mt-1 text-xs text-red-600">{err}</p>}
                </div>
              );
            })}
          </div>
          {resourceErrors.cpu_pair && (
            <p className="mt-2 text-xs text-red-600">{resourceErrors.cpu_pair}</p>
          )}
          {resourceErrors.memory_pair && (
            <p className="mt-2 text-xs text-red-600">{resourceErrors.memory_pair}</p>
          )}
        </div>
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Browser Defaults</h3>
        <p className="text-xs text-gray-500 mb-4">Browser settings used to launch a browser for each agent.</p>
        <div key={resetKey} className="space-y-4">
          <div>
            <label className="block text-xs text-gray-500 mb-1">Image</label>
            <input
              type="text"
              defaultValue={settings.default_browser_image ?? ""}
              onChange={(e) => setResources((r) => ({ ...r, default_browser_image: e.target.value }))}
              placeholder="claworc/chromium-browser:latest"
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div className="grid grid-cols-2 gap-4">
            <div>
              <label className="block text-xs text-gray-500 mb-1">Idle Timeout (min)</label>
              <input
                type="number"
                min={1}
                defaultValue={
                  (settings as unknown as Record<string, unknown>)
                    .default_browser_idle_minutes as string ?? "15"
                }
                onChange={(e) => setResources((r) => ({ ...r, default_browser_idle_minutes: e.target.value }))}
                className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
              />
            </div>
            <div>
              <label className="block text-xs text-gray-500 mb-1">Ready Timeout (sec)</label>
              <input
                type="number"
                min={5}
                defaultValue={
                  (settings as unknown as Record<string, unknown>)
                    .default_browser_ready_seconds as string ?? "60"
                }
                onChange={(e) => setResources((r) => ({ ...r, default_browser_ready_seconds: e.target.value }))}
                className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
              />
            </div>
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">Resolution</label>
            <input
              type="text"
              defaultValue={settings.default_vnc_resolution ?? "1920x1080"}
              onChange={(e) => setResources((r) => ({ ...r, default_vnc_resolution: e.target.value }))}
              placeholder="e.g., 1920x1080"
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">User-Agent</label>
            <input
              type="text"
              defaultValue={settings.default_user_agent ?? ""}
              onChange={(e) => setResources((r) => ({ ...r, default_user_agent: e.target.value }))}
              placeholder="Leave empty to use browser default"
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
          </div>
          <div>
            <label className="block text-xs text-gray-500 mb-1">Proxy</label>
            <input
              type="text"
              defaultValue={settings.default_proxy_url ?? ""}
              onChange={(e) => setResources((r) => ({ ...r, default_proxy_url: e.target.value }))}
              placeholder="http://user:pass@proxy.example.com:8080"
              autoComplete="off"
              spellCheck={false}
              className="w-full px-3 py-1.5 border border-gray-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
            />
            <p className="mt-1 text-xs text-gray-500">
              Routes each agent's browser and outbound HTTP traffic through this proxy (http, https or socks5).
              Agents can override it. Leave empty to connect directly. Saving restarts running agents that use it.
            </p>
          </div>
        </div>
      </div>

      <MemorySettingsEditor
        key={`mem-${JSON.stringify(settings.default_memory_settings)}`}
        title="Memory Defaults"
        description="OpenClaw builtin memory (embedding provider, search knobs, citations) for agents without a per-agent override."
        settings={settings.default_memory_settings ?? {}}
        footnote="Saving restarts the openclaw-gateway service on every running agent."
        onSave={handleSaveMemoryDefaults}
        isSaving={placementMutation.isPending}
      />

      <ContextEngineSettingsEditor
        key={`ctxeng-${JSON.stringify(settings.default_context_engine)}-${JSON.stringify(settings.default_context_engine_settings)}`}
        title="Context Engine Defaults"
        description="OpenClaw context engine (plugins.slots.contextEngine) for agents without a per-agent override. Legacy is OpenClaw's built-in engine; Lossless Context Management is a plugin engine with DAG-based summarization and lossless recall."
        engine={settings.default_context_engine === "lossless-claw" ? "lossless-claw" : "legacy"}
        engineOptions={[
          { value: "legacy", label: "Legacy (OpenClaw default)" },
          { value: "lossless-claw", label: "Lossless Context Management" },
        ]}
        losslessClaw={settings.default_context_engine_settings ?? {}}
        sessionReset={settings.default_session_reset ?? {}}
        effectiveSessionReset={settings.default_session_reset ?? {}}
        footnote="Changing the pinned lossless-claw release updates and restarts affected gateways; other context-engine settings apply live."
        onSave={handleSaveContextEngineDefaults}
        isSaving={placementMutation.isPending}
      />

      <EnvVarsEditor
        values={settings.default_env_vars ?? {}}
        title="Environment Variables"
        description="Passed to every agent container at start. Per-agent values override these when the name matches. Values are encrypted at rest. Saving restarts every running agent so the change takes effect immediately."
        onSave={handleSaveEnvVars}
        isSaving={isSaving}
        emptyMessage="No global environment variables set."
      />

      {/* Ports — Kubernetes only */}
      {isKubernetes && (
        <PortsEditor
          values={settings.default_ports ?? []}
          title="Ports"
          description="Additional TCP ports exposed by every new pod and published via a ClusterIP Service of the same name. Applied only when a new agent is created; changing this does not affect existing agents."
          onSave={handleSaveGlobalPorts}
          isSaving={placementMutation.isPending}
        />
      )}

      {/* Annotations — Kubernetes only */}
      {isKubernetes && (
        <div className="bg-white rounded-lg border border-gray-200 p-6 space-y-6">
          <div>
            <h3 className="text-sm font-medium text-gray-900 mb-0.5">Annotations</h3>
            <p className="text-xs text-gray-500">
              Applied only when a new agent is created. Changing these values does not affect existing agents.
            </p>
          </div>

          <SimpleKVEditor
            values={settings.default_pod_annotations ?? {}}
            title="Pod Annotations"
            description="Metadata annotations applied to the pod template. Useful for tools like Karpenter, Datadog, or custom controllers."
            onSave={handleSaveGlobalPodAnnotations}
            isSaving={placementMutation.isPending}
            emptyMessage="No global pod annotations."
            keyPlaceholder="karpenter.sh/do-not-disrupt"
            valuePlaceholder="true"
          />

          <SimpleKVEditor
            values={settings.default_service_account_annotations ?? {}}
            title="Service Account Annotations"
            description="Annotations on the dedicated ServiceAccount claworc creates for each new instance (e.g. for external secret-store auth methods keyed off SA identity). Leave empty to run under the namespace's default ServiceAccount."
            onSave={handleSaveGlobalServiceAccountAnnotations}
            isSaving={placementMutation.isPending}
            emptyMessage="No global service account annotations."
            keyPlaceholder="vault.hashicorp.com/role"
            valuePlaceholder="my-app"
          />
        </div>
      )}

      {/* Node Placement — Kubernetes only */}
      {isKubernetes && (
        <div className="bg-white rounded-lg border border-gray-200 p-6 space-y-6">
          <div>
            <h3 className="text-sm font-medium text-gray-900 mb-0.5">Node Placement</h3>
            <p className="text-xs text-gray-500">
              Applied only when a new agent is created. Changing these values does not affect existing agents.
            </p>
          </div>

          <SimpleKVEditor
            values={settings.default_node_selector ?? {}}
            title="Node Selector"
            description="Schedule new pods only on nodes matching all these labels."
            onSave={handleSaveGlobalNodeSelector}
            isSaving={placementMutation.isPending}
            emptyMessage="No global node selector."
            keyPlaceholder="topology.kubernetes.io/zone"
            valuePlaceholder="us-east-1a"
          />

          <TolerationsEditor
            values={settings.default_tolerations ?? []}
            title="Tolerations"
            description="Tolerations applied to every new pod."
            onSave={handleSaveGlobalTolerations}
            isSaving={placementMutation.isPending}
          />

          <AffinityEditor
            value={settings.default_affinity ?? ""}
            title="Affinity (JSON)"
            description="Raw K8s affinity spec — nodeAffinity, podAffinity, podAntiAffinity."
            onSave={handleSaveGlobalAffinity}
            isSaving={placementMutation.isPending}
            emptyMessage="No global affinity configured."
          />
        </div>
      )}
    </div>
  );
}

// ---------- Misc tab ----------

function MiscTab({
  settings,
  pendingAnalyticsConsent,
  setPendingAnalyticsConsent,
}: {
  settings: Settings;
  pendingAnalyticsConsent: "opt_in" | "opt_out" | null;
  setPendingAnalyticsConsent: (v: "opt_in" | "opt_out" | null) => void;
}) {
  const queryClient = useQueryClient();

  const fingerprint = useQuery({
    queryKey: ["ssh-fingerprint"],
    queryFn: fetchSSHFingerprint,
    staleTime: 60_000,
  });
  const rotateMutation = useMutation({
    mutationFn: rotateSSHKey,
    onSuccess: () => {
      successToast("SSH key rotated successfully");
      queryClient.invalidateQueries({ queryKey: ["ssh-fingerprint"] });
    },
    onError: (err) => errorToast("Failed to rotate SSH key", err),
  });

  const [selfUpdateConfirmOpen, setSelfUpdateConfirmOpen] = useState(false);
  const selfUpdateMutation = useMutation({
    mutationFn: selfUpdateControlPlane,
    onSuccess: () => {
      successToast(
        "Update started — the dashboard will be briefly unreachable while it restarts.",
      );
    },
    onError: (err) => errorToast("Failed to start control plane update", err),
  });

  const connectorEnabled = settings.connector_enabled === true || settings.connector_enabled === "true";
  const connectorStatus = useConnectorStatus(connectorEnabled);
  const connectorMutation = useUpdateSettings();
  const [connectorImageDraft, setConnectorImageDraft] = useState(settings.connector_image || "");
  const connectorImageDirty = connectorImageDraft !== (settings.connector_image || "");
  const [connectorOriginDraft, setConnectorOriginDraft] = useState(settings.connector_origin || "");
  const connectorOriginDirty = connectorOriginDraft !== (settings.connector_origin || "");
  const connectorUpdateImageMutation = useMutation({
    mutationFn: updateConnectorImage,
    onSuccess: () => {
      successToast("Pulling the latest connector image and restarting — status will update shortly.");
      connectorStatus.refetch();
    },
    onError: (err) => errorToast("Failed to update connector image", err),
  });

  const openbaoEnabled = settings.openbao_enabled === true || settings.openbao_enabled === "true";
  const openbaoStatus = useOpenbaoStatus(openbaoEnabled);
  const openbaoMutation = useUpdateSettings();
  const [openbaoImageDraft, setOpenbaoImageDraft] = useState(settings.openbao_image || "");
  const openbaoImageDirty = openbaoImageDraft !== (settings.openbao_image || "");
  const sharedSecretSets = useSharedSecretSets();
  const createSharedSetMutation = useCreateSharedSecretSet();
  const deleteSharedSetMutation = useDeleteSharedSecretSet();
  const [newSharedSetName, setNewSharedSetName] = useState("");
  const resetTokensMutation = useResetOpenbaoTokens();
  const [confirmResetTokens, setConfirmResetTokens] = useState(false);

  return (
    <div className="space-y-8 max-w-2xl">
      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-2">
          <div>
            <h3 className="text-sm font-medium text-gray-900">Voice-message transcription</h3>
            <p className="text-xs text-gray-500 mt-1">
              Transcribe inbound audio attachments for every agent with the managed OpenAI provider.
              This only writes hot-reloadable OpenClaw config: no plugin, sidecar, startup probe, or
              agent restart is added.
            </p>
          </div>
          <label className="inline-flex items-center gap-2 cursor-pointer text-xs text-gray-700 shrink-0">
            <input
              type="checkbox"
              checked={settings.default_audio_transcription === true || settings.default_audio_transcription === "true"}
              disabled={connectorMutation.isPending}
              onChange={(e) => connectorMutation.mutate({ default_audio_transcription: e.target.checked })}
            />
            Enabled
          </label>
        </div>
        <p className="text-xs text-amber-700 bg-amber-50 border border-amber-100 rounded-md p-2.5">
          Audio is sent to the selected provider for transcription. Agents without a compatible managed
          OpenAI provider will report a transcription error until one is configured.
        </p>
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-2">
          <h3 className="text-sm font-medium text-gray-900 flex items-center gap-1.5">
            <Key size={14} />
            SSH Tunnel
          </h3>
          <button
            onClick={() => rotateMutation.mutate()}
            disabled={rotateMutation.isPending}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            <RefreshCw size={12} className={rotateMutation.isPending ? "animate-spin" : ""} />
            {rotateMutation.isPending ? "Rotating..." : "Rotate Key"}
          </button>
        </div>
        <p className="text-xs text-gray-500 mb-3">
          Global control plane SSH key used to connect to all instances.
        </p>
        {fingerprint.isLoading && <p className="text-xs text-gray-400">Loading...</p>}
        {fingerprint.isError && <p className="text-xs text-red-600">Failed to load fingerprint.</p>}
        {fingerprint.data && (
          <div className="bg-gray-50 border border-gray-200 rounded-md p-3">
            <div className="mb-2">
              <dt className="text-xs text-gray-500 mb-0.5">Fingerprint</dt>
              <dd className="text-xs font-mono text-gray-900 break-all">{fingerprint.data.fingerprint}</dd>
            </div>
            <div>
              <dt className="text-xs text-gray-500 mb-0.5">Public Key</dt>
              <dd className="text-xs font-mono text-gray-700 break-all whitespace-pre-wrap leading-relaxed">
                {fingerprint.data.public_key.trim()}
              </dd>
            </div>
          </div>
        )}
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-2">
          <h3 className="text-sm font-medium text-gray-900 flex items-center gap-1.5">
            <RefreshCw size={14} />
            Control Plane
          </h3>
          <button
            onClick={() => setSelfUpdateConfirmOpen(true)}
            disabled={selfUpdateMutation.isPending}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            <RefreshCw size={12} className={selfUpdateMutation.isPending ? "animate-spin" : ""} />
            {selfUpdateMutation.isPending ? "Updating..." : "Check for Updates"}
          </button>
        </div>
        <p className="text-xs text-gray-500">
          Pulls the latest Claworc image and restarts the control plane in place. Running agent
          instances are not affected. The dashboard will be briefly unreachable while it restarts
          (usually under a minute).
        </p>
        {selfUpdateConfirmOpen && (
          <ConfirmDialog
            title="Update Claworc control plane?"
            message="This pulls the latest image and restarts the control plane now. The dashboard will be briefly unreachable while it comes back up. Running agent instances keep running and are not affected."
            confirmLabel="Update Now"
            onCancel={() => setSelfUpdateConfirmOpen(false)}
            onConfirm={() => {
              setSelfUpdateConfirmOpen(false);
              selfUpdateMutation.mutate();
            }}
          />
        )}
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-2">
          <h3 className="text-sm font-medium text-gray-900">Managed OpenConnector</h3>
          <label className="inline-flex items-center gap-2 cursor-pointer text-xs text-gray-700">
            <input
              type="checkbox"
              checked={connectorEnabled}
              disabled={connectorMutation.isPending}
              onChange={(e) => {
                connectorMutation.mutate(
                  { connector_enabled: e.target.checked ? "true" : "false" },
                  {
                    onSuccess: () =>
                      successToast(
                        e.target.checked
                          ? "Managed connector enabled — the service is starting up."
                          : "Managed connector disabled.",
                      ),
                    onError: (err) => errorToast("Failed to update connector setting", err),
                  },
                );
              }}
            />
            Enabled
          </label>
        </div>
        <p className="text-xs text-gray-500 mb-3">
          Runs a single shared OpenConnector (OOMOL Connect) service that every agent instance can
          reach for third-party provider actions. Each agent gets its own scoped runtime token,
          minted automatically — no shared secret pasted into every instance's env vars.
        </p>
        {connectorEnabled && (
          <div className="bg-gray-50 border border-gray-200 rounded-md p-3 space-y-3">
            <div className="flex items-center gap-2 text-xs">
              <span className="text-gray-500">Status:</span>
              {connectorStatus.isLoading && <span className="text-gray-400">Loading…</span>}
              {connectorStatus.data && (
                <span
                  className={
                    connectorStatus.data.status === "running"
                      ? "text-green-700 font-medium"
                      : connectorStatus.data.status === "error"
                        ? "text-red-600 font-medium"
                        : "text-amber-600 font-medium"
                  }
                >
                  {connectorStatus.data.status}
                </span>
              )}
              {connectorStatus.data && !connectorStatus.data.configured && (
                <span className="text-amber-600">(secrets not yet generated)</span>
              )}
              <button
                type="button"
                onClick={() => connectorUpdateImageMutation.mutate()}
                disabled={connectorUpdateImageMutation.isPending}
                title="Pull the latest image for the currently configured tag and restart the connector"
                className="ml-auto inline-flex items-center gap-1 px-2 py-1 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <RefreshCw size={11} className={connectorUpdateImageMutation.isPending ? "animate-spin" : ""} />
                {connectorUpdateImageMutation.isPending ? "Updating…" : "Update image"}
              </button>
            </div>
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">Image</label>
              <div className="flex gap-2">
                <input
                  type="text"
                  value={connectorImageDraft}
                  onChange={(e) => setConnectorImageDraft(e.target.value)}
                  placeholder="ghcr.io/shaunbarlow/open-connector:tip"
                  className="flex-1 px-3 py-1.5 border border-gray-300 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
                {connectorImageDirty && (
                  <button
                    type="button"
                    onClick={() =>
                      connectorMutation.mutate(
                        { connector_image: connectorImageDraft },
                        {
                          onSuccess: () => successToast("Connector image updated"),
                          onError: (err) => errorToast("Failed to update connector image", err),
                        },
                      )
                    }
                    disabled={connectorMutation.isPending}
                    className="px-3 py-1.5 text-xs font-medium text-white bg-blue-600 rounded-md hover:bg-blue-700 disabled:opacity-50"
                  >
                    Save
                  </button>
                )}
              </div>
              <p className="text-xs text-gray-400 mt-1">
                Save, then use “Update image” above to pull this reference now and restart the
                connector on it. A saved change alone only takes effect on the next re-apply
                (toggling the feature off/on, or a control plane restart).
              </p>
            </div>
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">
                OAuth callback origin
              </label>
              <div className="flex gap-2">
                <input
                  type="text"
                  value={connectorOriginDraft}
                  onChange={(e) => setConnectorOriginDraft(e.target.value)}
                  placeholder="leave blank to auto-derive from this Claworc's own public origin"
                  className="flex-1 px-3 py-1.5 border border-gray-300 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
                {connectorOriginDirty && (
                  <button
                    type="button"
                    onClick={() =>
                      connectorMutation.mutate(
                        { connector_origin: connectorOriginDraft },
                        {
                          onSuccess: () =>
                            successToast(
                              "Connector OAuth origin updated — toggle the connector off/on or use “Update image” to apply it.",
                            ),
                          onError: (err) => errorToast("Failed to update connector origin", err),
                        },
                      )
                    }
                    disabled={connectorMutation.isPending}
                    className="px-3 py-1.5 text-xs font-medium text-white bg-blue-600 rounded-md hover:bg-blue-700 disabled:opacity-50"
                  >
                    Save
                  </button>
                )}
              </div>
              <p className="text-xs text-gray-400 mt-1">
                Blank auto-derives from Claworc's own public origin (the same host WebAuthn is
                configured for) plus the <code>/connector</code> proxy prefix this deployment mounts
                OpenConnector under. Set this only to override that — e.g. if Claworc sits behind a
                different public hostname than what it thinks its own origin is.
                {connectorStatus.data?.resolved_origin && (
                  <>
                    {" "}Currently applied:{" "}
                    <code className="font-mono">
                      {connectorStatus.data.resolved_origin}/oauth/callback
                    </code>{" "}
                    ({connectorStatus.data.origin_source === "auto" ? "auto-derived" : "explicit"}).
                    Register that URL as the redirect URI with each third-party OAuth app.
                  </>
                )}
                {connectorStatus.data && !connectorStatus.data.resolved_origin && (
                  <>
                    {" "}No origin could be derived (RP_ORIGINS is unset) — OAuth flows through this
                    connector will silently fail until one is set here.
                  </>
                )}
              </p>
            </div>
            <div>
              <a
                href="/connector/"
                target="_blank"
                rel="noreferrer"
                className="text-xs text-blue-600 hover:underline"
              >
                Open OpenConnector dashboard →
              </a>
            </div>
          </div>
        )}
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <div className="flex items-center justify-between mb-2">
          <h3 className="text-sm font-medium text-gray-900">Managed OpenBao (secrets)</h3>
          <label className="inline-flex items-center gap-2 cursor-pointer text-xs text-gray-700">
            <input
              type="checkbox"
              checked={openbaoEnabled}
              disabled={openbaoMutation.isPending}
              onChange={(e) => {
                openbaoMutation.mutate(
                  { openbao_enabled: e.target.checked ? "true" : "false" },
                  {
                    onSuccess: () =>
                      successToast(
                        e.target.checked
                          ? "Managed OpenBao enabled — the service is starting up and will auto-initialize."
                          : "Managed OpenBao disabled. Its data volume and stored credentials are kept, so re-enabling won't need re-initialization.",
                      ),
                    onError: (err) => errorToast("Failed to update OpenBao setting", err),
                  },
                );
              }}
            />
            Enabled
          </label>
        </div>
        <p className="text-xs text-gray-500 mb-3">
          Optional. Runs a single shared, self-hosted OpenBao instance for agents that need managed
          secret storage. Most setups don't need this — leave it off unless an agent actually needs
          it. Each agent gets its own always-on read/write secret namespace, plus optional read or
          read/write access to named shared secret sets you create below.
        </p>
        {openbaoEnabled && (
          <div className="bg-gray-50 border border-gray-200 rounded-md p-3 space-y-3">
            <div className="flex items-center gap-2 text-xs">
              <span className="text-gray-500">Status:</span>
              {openbaoStatus.isLoading && <span className="text-gray-400">Loading…</span>}
              {openbaoStatus.data && (
                <span
                  className={
                    openbaoStatus.data.status === "running"
                      ? "text-green-700 font-medium"
                      : openbaoStatus.data.status === "error"
                        ? "text-red-600 font-medium"
                        : "text-amber-600 font-medium"
                  }
                >
                  {openbaoStatus.data.status}
                </span>
              )}
              {openbaoStatus.data?.status === "running" && openbaoStatus.data.sealed && (
                <span className="text-amber-600">(sealed — auto-unsealing)</span>
              )}
              {openbaoStatus.data?.status === "running" && !openbaoStatus.data.configured && (
                <span className="text-amber-600">(initializing…)</span>
              )}
            </div>
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">Image</label>
              <div className="flex gap-2">
                <input
                  type="text"
                  value={openbaoImageDraft}
                  onChange={(e) => setOpenbaoImageDraft(e.target.value)}
                  placeholder="openbao/openbao:latest"
                  className="flex-1 px-3 py-1.5 border border-gray-300 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
                {openbaoImageDirty && (
                  <button
                    type="button"
                    onClick={() =>
                      openbaoMutation.mutate(
                        { openbao_image: openbaoImageDraft },
                        {
                          onSuccess: () => successToast("OpenBao image updated"),
                          onError: (err) => errorToast("Failed to update OpenBao image", err),
                        },
                      )
                    }
                    disabled={openbaoMutation.isPending}
                    className="px-3 py-1.5 text-xs font-medium text-white bg-blue-600 rounded-md hover:bg-blue-700 disabled:opacity-50"
                  >
                    Save
                  </button>
                )}
              </div>
              <p className="text-xs text-gray-400 mt-1">
                Saved changes take effect on the next re-apply (toggling the feature off/on, or a
                control plane restart).
              </p>
            </div>

            <div className="pt-2 border-t border-gray-200">
              <h4 className="text-xs font-medium text-gray-700 mb-1">Shared secret sets</h4>
              <p className="text-xs text-gray-400 mb-2">
                Named groups of secrets that agents can be granted read or read/write access to,
                from each agent's own settings page.
              </p>
              {sharedSecretSets.data && sharedSecretSets.data.length > 0 && (
                <div className="divide-y divide-gray-200 border-y border-gray-200 mb-2">
                  {sharedSecretSets.data.map((s) => (
                    <div key={s.id} className="py-1.5 flex items-center justify-between gap-2">
                      <span className="text-xs font-mono text-gray-900">{s.name}</span>
                      <button
                        type="button"
                        title="Delete"
                        onClick={() => deleteSharedSetMutation.mutate(s.id)}
                        disabled={deleteSharedSetMutation.isPending}
                        className="p-1 text-gray-400 hover:text-red-600 disabled:opacity-50"
                      >
                        <Trash2 size={12} />
                      </button>
                    </div>
                  ))}
                </div>
              )}
              <div className="flex gap-2">
                <input
                  type="text"
                  value={newSharedSetName}
                  onChange={(e) => setNewSharedSetName(e.target.value)}
                  placeholder="e.g. shared-github-creds"
                  className="flex-1 px-3 py-1.5 border border-gray-300 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
                <button
                  type="button"
                  onClick={() => {
                    if (!newSharedSetName.trim()) return;
                    createSharedSetMutation.mutate(newSharedSetName.trim(), {
                      onSuccess: () => setNewSharedSetName(""),
                    });
                  }}
                  disabled={createSharedSetMutation.isPending || !newSharedSetName.trim()}
                  className="inline-flex items-center gap-1 px-3 py-1.5 text-xs font-medium text-gray-700 bg-white border border-gray-300 rounded-md hover:bg-gray-50 disabled:opacity-50"
                >
                  <Plus size={12} />
                  Add
                </button>
              </div>
              <p className="text-xs text-gray-400 mt-1">
                Lowercase letters, numbers, and hyphens only, starting with a letter.
              </p>
            </div>

            <div className="pt-2 border-t border-gray-200">
              <h4 className="text-xs font-medium text-gray-700 mb-1">Agent tokens</h4>
              <p className="text-xs text-gray-400 mb-2">
                Each agent holds a long-lived token minted once, so changes that only apply when a
                token is created won't reach tokens already issued. Dropping them revokes every
                agent's token immediately and mints a replacement. Running agents are restarted to
                pick up the new value.
              </p>
              <button
                type="button"
                onClick={() => setConfirmResetTokens(true)}
                disabled={resetTokensMutation.isPending || !openbaoStatus.data?.configured}
                className="inline-flex items-center gap-1 px-3 py-1.5 text-xs font-medium text-red-700 bg-white border border-red-300 rounded-md hover:bg-red-50 disabled:opacity-50"
              >
                <RefreshCw size={12} className={resetTokensMutation.isPending ? "animate-spin" : ""} />
                {resetTokensMutation.isPending ? "Re-minting…" : "Drop & re-mint agent tokens"}
              </button>
              {!openbaoStatus.data?.configured && (
                <p className="text-xs text-gray-400 mt-1">
                  Available once OpenBao has finished initializing.
                </p>
              )}
              {confirmResetTokens && (
                <ConfirmDialog
                  title="Drop and re-mint agent tokens?"
                  message="Every agent's current OpenBao token is revoked immediately and replaced with a new one. Any running agent is restarted to receive it, and an agent mid-task will lose access to OpenBao until it comes back. Secrets already stored in OpenBao are not affected."
                  confirmLabel="Drop & Re-mint"
                  onCancel={() => setConfirmResetTokens(false)}
                  onConfirm={() => {
                    setConfirmResetTokens(false);
                    resetTokensMutation.mutate();
                  }}
                />
              )}
            </div>
          </div>
        )}
      </div>

      <div className="bg-white rounded-lg border border-gray-200 p-6">
        <h3 className="text-sm font-medium text-gray-900 mb-1">Anonymous Analytics</h3>
        <p className="text-xs text-gray-500 mb-4">
          Help us improve Claworc by sharing anonymous usage statistics. We never collect API keys, env-var values, file paths, or instance names. See{" "}
          <a href="https://claworc.com/docs/analytics" className="text-blue-600 hover:underline" target="_blank" rel="noreferrer">
            what's collected
          </a>
          .
        </p>
        <div className="space-y-4">
          <label className="inline-flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              checked={
                (pendingAnalyticsConsent ?? settings.analytics_consent) ===
                "opt_in"
              }
              onChange={(e) =>
                setPendingAnalyticsConsent(
                  e.target.checked ? "opt_in" : "opt_out",
                )
              }
              className="h-4 w-4 text-blue-600 rounded border-gray-300"
            />
            <span className="text-sm text-gray-700">Share anonymous usage statistics</span>
          </label>
          <div>
            <dt className="text-xs text-gray-500 mb-1">Installation ID</dt>
            <dd className="text-xs font-mono text-gray-700 break-all">{settings.installation_id || "—"}</dd>
          </div>
        </div>
      </div>
    </div>
  );
}
