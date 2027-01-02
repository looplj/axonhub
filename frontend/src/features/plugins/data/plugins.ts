import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { GRAPHQL_ENDPOINT, graphqlRequest } from '@/gql/graphql';
import { toast } from 'sonner';
import { ensureFreshAccessToken } from '@/lib/auth-session';
import i18n from '@/lib/i18n';

export const PLUGIN_SECRET_MASK = '******';

const PLUGIN_FIELDS = `
  id
  pluginID
  name
  version
  description
  enabled
  priority
  builtin
  grantedPermissions
  manifestPermissions
  grantedNetwork
  manifestNetwork
  manifestHooks {
    request { enabled requestTypes }
    attempt { enabled apiFormats }
  }
  configFields {
    name
    type
    title
    description
    format
    enumValues
    minimum
    maximum
    defaultJSON
    required
    labelsFromKV
  }
  config
  runtimeStatus
  runtimeError
`;

const PLUGINS_QUERY = `
  query Plugins {
    pluginRuntimeStatuses {
      id
      pluginID
      status
      reason
      overloaded
      protectedDrops
      overriddenByPassThrough
    }
    plugins {
      ${PLUGIN_FIELDS}
    }
  }
`;

const INSTALL_PLUGIN_MUTATION = `
  mutation InstallPlugin($file: Upload!, $grantedPermissions: [String!], $grantedNetwork: [String!]) {
    installPlugin(file: $file, grantedPermissions: $grantedPermissions, grantedNetwork: $grantedNetwork) {
      plugin {
        ${PLUGIN_FIELDS}
      }
      upgradePreview {
        currentVersion
        newVersion
        permissions
        network
        events
        hooks
        pages
        actions
      }
    }
  }
`;

const ENABLE_PLUGIN_MUTATION = `
  mutation EnablePlugin($id: ID!, $grantedPermissions: [String!]!, $grantedNetwork: [String!]!) {
    enablePlugin(id: $id, grantedPermissions: $grantedPermissions, grantedNetwork: $grantedNetwork) {
      ${PLUGIN_FIELDS}
    }
  }
`;

const DISABLE_PLUGIN_MUTATION = `
  mutation DisablePlugin($id: ID!) {
    disablePlugin(id: $id) {
      ${PLUGIN_FIELDS}
    }
  }
`;

const UPDATE_PLUGIN_SETTINGS_MUTATION = `
  mutation UpdatePluginSettings($id: ID!, $priority: Int!, $config: Map!) {
    updatePluginSettings(id: $id, priority: $priority, config: $config) {
      ${PLUGIN_FIELDS}
    }
  }
`;

const DELETE_PLUGIN_MUTATION = `
  mutation DeletePlugin($id: ID!, $purgeTables: Boolean) {
    deletePlugin(id: $id, purgeTables: $purgeTables)
  }
`;

const PLUGIN_MARKET_QUERY = `
  query PluginMarket {
    pluginMarket {
      id
      name
      description
      version
      axonhubVersion
      installedVersion
      updateFrom
    }
  }
`;

const INSTALL_PLUGIN_FROM_MARKET_MUTATION = `
  mutation InstallPluginFromMarket($pluginID: String!, $version: String!, $grantedPermissions: [String!], $grantedNetwork: [String!]) {
    installPluginFromMarket(pluginID: $pluginID, version: $version, grantedPermissions: $grantedPermissions, grantedNetwork: $grantedNetwork) {
      plugin {
        ${PLUGIN_FIELDS}
      }
      upgradePreview {
        currentVersion
        newVersion
        permissions
        network
        events
        hooks
        pages
        actions
      }
    }
  }
`;

export interface PluginConfigField {
  name: string;
  type: string;
  title: string;
  description: string;
  format: string;
  enumValues: string[];
  minimum?: number | null;
  maximum?: number | null;
  defaultJSON: string;
  required: boolean;
  labelsFromKV: string;
}

/** Required fields with no stored value and no default; the server refuses to enable the plugin while any remain. */
export function missingRequiredConfig(plugin: Plugin): PluginConfigField[] {
  return plugin.configFields.filter((field) => {
    if (!field.required) {
      return false;
    }
    const value = plugin.config[field.name];
    if (value !== undefined && value !== null && value !== '' && !(Array.isArray(value) && value.length === 0)) {
      return false;
    }
    return field.defaultJSON === '' || field.defaultJSON === 'null' || field.defaultJSON === '""' || field.defaultJSON === '[]';
  });
}

export interface PluginManifestRequestHook {
  enabled: boolean;
  requestTypes: string[];
}

export interface PluginManifestAttemptHook {
  enabled: boolean;
  apiFormats: string[];
}

export interface PluginManifestHooks {
  request: PluginManifestRequestHook | null;
  attempt: PluginManifestAttemptHook | null;
}

export interface Plugin {
  id: string;
  pluginID: string;
  name: string;
  version: string;
  description: string;
  enabled: boolean;
  priority: number;
  builtin: boolean;
  grantedPermissions: string[];
  manifestPermissions: string[];
  grantedNetwork: string[];
  manifestNetwork: string[];
  manifestHooks: PluginManifestHooks;
  configFields: PluginConfigField[];
  config: Record<string, unknown>;
  runtimeStatus: string;
  runtimeError: string;
  overloaded?: number;
  protectedDrops?: number;
  overriddenByPassThrough?: number;
}

export interface PluginRuntimeStatus {
  id: string;
  pluginID: string;
  status: string;
  reason: string;
  overloaded: number;
  protectedDrops: number;
  overriddenByPassThrough: number;
}

export interface PluginUpgradePreview {
  currentVersion: string;
  newVersion: string;
  permissions: string[];
  network: string[];
  events: string[];
  hooks: string[];
  pages: string[];
  actions: string[];
}

export interface PluginInstallResult {
  plugin: Plugin | null;
  upgradePreview: PluginUpgradePreview | null;
}

export interface PluginsQueryResult {
  plugins: Plugin[];
  pluginRuntimeStatuses: PluginRuntimeStatus[];
}

export interface PluginMarketEntry {
  id: string;
  name: string;
  description: string;
  version: string;
  axonhubVersion: string;
  installedVersion: string | null;
  updateFrom: string | null;
}

export interface PluginMarketQueryResult {
  pluginMarket: PluginMarketEntry[];
}

export function usePlugins() {
  return useQuery({
    queryKey: ['plugins'],
    queryFn: () => graphqlRequest<PluginsQueryResult>(PLUGINS_QUERY),
  });
}

const PLUGIN_CONFIG_LABELS_QUERY = `
  query PluginConfigLabels($id: ID!) {
    pluginConfigLabels(id: $id) { field reference label }
  }
`;

type PluginConfigLabel = { field: string; reference: string; label: string };

export function usePluginConfigLabels(id: string, enabled: boolean) {
  return useQuery({
    queryKey: ['pluginConfigLabels', id],
    queryFn: async () =>
      (await graphqlRequest<{ pluginConfigLabels: PluginConfigLabel[] }>(PLUGIN_CONFIG_LABELS_QUERY, { id })).pluginConfigLabels,
    enabled,
    refetchInterval: 5000,
  });
}

export async function installPlugin(
  file: File,
  grantedPermissions: string[] | null,
  grantedNetwork: string[] | null
): Promise<PluginInstallResult> {
  const formData = new FormData();
  formData.append(
    'operations',
    JSON.stringify({
      query: INSTALL_PLUGIN_MUTATION,
      variables: { file: null, grantedPermissions, grantedNetwork },
    })
  );
  formData.append('map', JSON.stringify({ '0': ['variables.file'] }));
  formData.append('0', file);

  const token = await ensureFreshAccessToken();
  const headers: Record<string, string> = {};
  if (token) headers.Authorization = `Bearer ${token}`;
  const response = await fetch(GRAPHQL_ENDPOINT, {
    method: 'POST',
    headers,
    body: formData,
  });

  const failure = () => new Error(i18n.t('plugins.upload.failed'));
  if (!response.headers.get('content-type')?.includes('application/json')) {
    throw failure();
  }
  const result = await response.json().catch(() => { throw failure(); });
  if (result.errors?.length) {
    throw new Error(result.errors[0].message);
  }
  if (!response.ok || !result.data?.installPlugin) throw failure();
  return result.data.installPlugin as PluginInstallResult;
}

export function useInstallPlugin() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      file,
      grantedPermissions,
      grantedNetwork,
    }: {
      file: File;
      grantedPermissions: string[] | null;
      grantedNetwork: string[] | null;
    }) => installPlugin(file, grantedPermissions, grantedNetwork),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginTasks'] });
      queryClient.invalidateQueries({ queryKey: ['pluginMarket'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
    },
  });
}

export function usePluginMarket(enabled = true) {
  return useQuery({
    queryKey: ['pluginMarket'],
    enabled,
    queryFn: () => graphqlRequest<PluginMarketQueryResult>(PLUGIN_MARKET_QUERY),
  });
}

export function useInstallPluginFromMarket() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      pluginID,
      version,
      grantedPermissions,
      grantedNetwork,
    }: {
      pluginID: string;
      version: string;
      grantedPermissions: string[] | null;
      grantedNetwork: string[] | null;
    }) =>
      graphqlRequest<{ installPluginFromMarket: PluginInstallResult }>(INSTALL_PLUGIN_FROM_MARKET_MUTATION, {
        pluginID,
        version,
        grantedPermissions,
        grantedNetwork,
      }).then((data) => data.installPluginFromMarket),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginTasks'] });
      queryClient.invalidateQueries({ queryKey: ['pluginMarket'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
    },
  });
}

export function useEnablePlugin() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      id,
      grantedPermissions,
      grantedNetwork,
    }: {
      id: string;
      grantedPermissions: string[];
      grantedNetwork: string[];
    }) => graphqlRequest<{ enablePlugin: Plugin }>(ENABLE_PLUGIN_MUTATION, { id, grantedPermissions, grantedNetwork }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginTasks'] });
      queryClient.invalidateQueries({ queryKey: ['pluginMarket'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
    },
    onError: (error: Error) => {
      toast.error(error.message || i18n.t('plugins.actions.failed'));
    },
  });
}

export function useDisablePlugin() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => graphqlRequest<{ disablePlugin: Plugin }>(DISABLE_PLUGIN_MUTATION, { id }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginTasks'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
      toast.success(i18n.t('plugins.actions.disabled'));
    },
    onError: (error: Error) => {
      toast.error(error.message || i18n.t('plugins.actions.failed'));
    },
  });
}

export function useUpdatePluginSettings() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, priority, config }: { id: string; priority: number; config: Record<string, unknown> }) =>
      graphqlRequest<{ updatePluginSettings: Plugin }>(UPDATE_PLUGIN_SETTINGS_MUTATION, { id, priority, config }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
      toast.success(i18n.t('plugins.config.saved'));
    },
    onError: (error: Error) => {
      toast.error(error.message || i18n.t('plugins.actions.failed'));
    },
  });
}

export function useDeletePlugin() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: { id: string; purgeTables: boolean }) =>
      graphqlRequest<{ deletePlugin: boolean }>(DELETE_PLUGIN_MUTATION, input),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['plugins'] });
      queryClient.invalidateQueries({ queryKey: ['pluginTasks'] });
      queryClient.invalidateQueries({ queryKey: ['pluginMarket'] });
      queryClient.invalidateQueries({ queryKey: ['pluginUIEntries'] });
      queryClient.invalidateQueries({ queryKey: ['plugin-ui-session'] });
      toast.success(i18n.t('plugins.actions.deleted'));
    },
    onError: (error: Error) => {
      toast.error(error.message || i18n.t('plugins.actions.failed'));
    },
  });
}

const PLUGIN_TASK_EXECUTION_FIELDS = 'id scheduledAt startedAt finishedAt status';

const PLUGIN_TASK_FIELDS = `
  key cron timezone overridden paused nextRunAt maxConcurrency
  runs { ${PLUGIN_TASK_EXECUTION_FIELDS} }
`;

const PLUGIN_TASKS_QUERY = `
  query PluginTasks($id: ID!) {
    pluginTasks(id: $id) { ${PLUGIN_TASK_FIELDS} }
  }
`;

const UPDATE_PLUGIN_TASK_MUTATION = `
  mutation UpdatePluginTask($id: ID!, $key: String!, $paused: Boolean!, $cron: String, $timezone: String, $maxConcurrency: Int) {
    updatePluginTask(id: $id, key: $key, paused: $paused, cron: $cron, timezone: $timezone, maxConcurrency: $maxConcurrency) {
      ${PLUGIN_TASK_FIELDS}
    }
  }
`;

const ENQUEUE_PLUGIN_TASK_MUTATION = `
  mutation EnqueuePluginTask($id: ID!, $key: String!) {
    enqueuePluginTask(id: $id, key: $key) { ${PLUGIN_TASK_EXECUTION_FIELDS} }
  }
`;

export interface PluginTaskExecution {
  id: number;
  scheduledAt?: string | null;
  startedAt: string;
  finishedAt?: string | null;
  status: string;
}

export interface PluginTask {
  key: string;
  cron: string;
  timezone: string;
  overridden: boolean;
  paused: boolean;
  maxConcurrency: number;
  nextRunAt?: string | null;
  runs: PluginTaskExecution[];
}

export function usePluginTasks(id?: string, poll = true) {
  return useQuery({
    queryKey: ['pluginTasks', id],
    enabled: Boolean(id),
    queryFn: async () =>
      (await graphqlRequest<{ pluginTasks: PluginTask[] }>(PLUGIN_TASKS_QUERY, { id })).pluginTasks,
    refetchInterval: (query) => (poll && query.state.data?.length ? 5000 : false),
  });
}

export function useUpdatePluginTask(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: { key: string; paused: boolean; cron?: string; timezone?: string; maxConcurrency?: number }) =>
      graphqlRequest<{ updatePluginTask: PluginTask }>(UPDATE_PLUGIN_TASK_MUTATION, { id, ...input }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['pluginTasks', id] }),
    onError: (error: Error) => toast.error(error.message || i18n.t('plugins.actions.failed')),
  });
}

export function useEnqueuePluginTask(id: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (key: string) => graphqlRequest<{ enqueuePluginTask: PluginTaskExecution }>(ENQUEUE_PLUGIN_TASK_MUTATION, { id, key }),
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['pluginTasks', id] }),
    onError: (error: Error) => toast.error(error.message || i18n.t('plugins.actions.failed')),
  });
}
