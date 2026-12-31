import type { ChannelModelEntry, ModelMapping } from './schema';

export interface ChannelModelGroup {
  model: string;
  originalVisible: boolean;
  aliases: ChannelModelEntry[];
}

// Keep upstream models as the anchors, even when their original request names
// are hidden. Only backend-resolved names are shown as usable aliases.
export function groupChannelModelEntries(models: string[], entries: ChannelModelEntry[]): ChannelModelGroup[] {
  const groups = new Map<string, ChannelModelGroup>();
  for (const model of models) {
    groups.set(model, { model, originalVisible: false, aliases: [] });
  }
  for (const entry of entries) {
    const group = groups.get(entry.actualModel);
    if (!group) continue;
    if (entry.requestModel === entry.actualModel) {
      group.originalVisible = true;
    } else {
      group.aliases.push(entry);
    }
  }
  return [...groups.values()];
}

export function filterChannelModelGroups(groups: ChannelModelGroup[], search: string): ChannelModelGroup[] {
  const query = search.trim().toLowerCase();
  return groups.filter(
    (group) => group.model.toLowerCase().includes(query) || group.aliases.some((alias) => alias.requestModel.toLowerCase().includes(query))
  );
}

export function getMissingChannelModels(
  supportedModels: string[],
  manualModels: string[],
  mappings: ModelMapping[] | null | undefined,
  catalog: { models: { id: string }[]; fallback: boolean; error?: string | null } | undefined
) {
  if (!catalog || catalog.fallback || catalog.error) return [];

  const fetched = new Set(catalog.models.map(({ id }) => id));
  const manual = new Set(manualModels);
  const targets = new Set(mappings?.map(({ to }) => to));
  return [...new Set(supportedModels)]
    .filter((model) => !fetched.has(model))
    .map((model) => ({ model, manual: manual.has(model), mapped: targets.has(model) }));
}
