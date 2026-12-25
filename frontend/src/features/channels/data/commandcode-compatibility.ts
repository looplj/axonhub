// Purpose: Derive the display relationship between Claude Code compatibility candidates and selected values for the settings picker and unit tests.
// Related files:
//   frontend/src/features/channels/components/commandcode-compatibility-settings.tsx
//   frontend/src/features/channels/components/channels-action-dialog.tsx
//   frontend/src/features/channels/data/use-channel-model-preview.ts
// Applicable rules:
//   .agents/rules/frontend-general.md
// Notes:
//   Candidates come only from the current dialog's supportedModels; preview visibility rules must not exclude models still in the list,
//   and stale preview data must not restore removed models. Selected values are preserved in full (including historical values absent from the current list),
//   are never merged into the candidate set, and are counted by actual selection.

export interface CompatibilityModelSelection {
  /** Upstream model IDs owned by the current channel (deduplicated, list order preserved), used as selectable candidates in the popover. */
  candidates: string[];
  /** Full selection stored in the form (including historical values no longer in the current list), deduplicated in saved order. */
  selected: string[];
  /** Selected models absent from current candidates; still shown in full and removable. */
  staleSelected: string[];
}

/** Deduplicate by exact ID (case-sensitive), preserving first-seen order and ignoring empty values. */
export function dedupeModelIds(models: readonly string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const model of models) {
    if (!model || seen.has(model)) continue;
    seen.add(model);
    result.push(model);
  }
  return result;
}

/**
 * Derive candidates from the current upstream model list and split selected values into
 * current-list values and historical leftovers.
 *
 * Hiding direct entries, hiding mapped models, prefixes, or lowercase request names are
 * request-side exposure rules. They must not exclude real IDs still in the current list
 * from candidates; multiple request aliases pointing to the same actual ID also yield only
 * one candidate. Preview entries are intentionally not accepted here: preview failures,
 * unfinished debounce, or stale cache never change candidates, and removed models cannot
 * reappear from stale preview data.
 */
export function buildCompatibilityModelSelection(args: {
  supportedModels: readonly string[];
  selectedModels: readonly string[] | null | undefined;
}): CompatibilityModelSelection {
  const candidates = dedupeModelIds(args.supportedModels);
  const candidateSet = new Set(candidates);
  const selected = dedupeModelIds(args.selectedModels ?? []);
  const staleSelected = selected.filter((model) => !candidateSet.has(model));
  return { candidates, selected, staleSelected };
}

/** Idempotently add a selection: return the original array unchanged if it already exists (including historical values), without appending duplicates. */
export function addCompatibilityModel(selected: readonly string[], model: string): string[] {
  if (!model || selected.includes(model)) return [...selected];
  return [...selected, model];
}

/** Toggle a candidate's selected state; deselecting removes it from the selection so it does not return as an ordinary new candidate (it was already selected). */
export function toggleCompatibilityModel(selected: readonly string[], model: string): string[] {
  return selected.includes(model) ? selected.filter((item) => item !== model) : addCompatibilityModel(selected, model);
}

/** Search matching: case-insensitive with trimmed whitespace; filters only by actual model ID and never rewrites saved values. */
export function filterCompatibilityCandidates(candidates: readonly string[], search: string): string[] {
  const query = search.trim().toLowerCase();
  if (!query) return [...candidates];
  return candidates.filter((model) => model.toLowerCase().includes(query));
}
