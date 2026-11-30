// Fuzzy filter of the model catalog over name, provider and id (spec §3.3).
// Every whitespace-separated token of the query must match one field as a
// case-insensitive subsequence; the score favours prefixes, word starts and
// contiguous runs, and penalises gaps.

import type { CatalogModel } from "../bridge/types";

/** score returns the match score of token in text, or null when it does not match. */
export function score(token: string, text: string): number | null {
  const t = token.toLowerCase();
  const s = text.toLowerCase();
  let total = 0;
  let last = -1;
  for (const ch of t) {
    const at = s.indexOf(ch, last + 1);
    if (at < 0) {
      return null;
    }
    if (at === 0) {
      total += 8;
    } else if (/[^a-z0-9]/.test(s[at - 1])) {
      total += 5;
    }
    total += at === last + 1 ? 3 : -Math.min(at - last - 1, 3);
    last = at;
  }
  return total;
}

function fields(m: CatalogModel): string[] {
  return [m.name, m.provider, m.id, `${m.provider}/${m.id}`];
}

/** matchModel scores a model against the query; null when some token matches no field. */
export function matchModel(query: string, m: CatalogModel): number | null {
  let total = 0;
  for (const token of query.trim().split(/\s+/).filter(Boolean)) {
    const best = Math.max(...fields(m).map((f) => score(token, f) ?? -Infinity));
    if (best === -Infinity) {
      return null;
    }
    total += best;
  }
  return total;
}

export interface Group {
  provider: string;
  models: CatalogModel[];
}

/**
 * filterModels keeps the models that match the query, grouped by provider.
 * With a query, groups and rows are ordered by score; without one, providers
 * are alphabetical and rows keep catalog order.
 */
export function filterModels(catalog: CatalogModel[], query: string): Group[] {
  const scored = catalog
    .map((model, index) => ({ model, index, score: matchModel(query, model) }))
    .filter((x): x is { model: CatalogModel; index: number; score: number } => x.score !== null);
  const hasQuery = query.trim() !== "";
  scored.sort((a, b) => (hasQuery ? b.score - a.score : 0) || a.index - b.index);
  const groups = new Map<string, Group>();
  for (const { model } of scored) {
    let g = groups.get(model.provider);
    if (!g) {
      g = { provider: model.provider, models: [] };
      groups.set(model.provider, g);
    }
    g.models.push(model);
  }
  const list = [...groups.values()];
  return hasQuery ? list : list.sort((a, b) => a.provider.localeCompare(b.provider));
}
