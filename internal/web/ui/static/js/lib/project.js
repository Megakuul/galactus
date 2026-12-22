// The settings of a project as the settings form sees them: which fields
// there are, what the empty values mean, what changed and how a live update
// meets a half-edited form. Pure, so it can be tested without a browser.

/** The fields PATCH /projects/{id} takes (docs/API.md, Revision 4). */
export const SETTING_KEYS = ['name', 'default_agent', 'account_id', 'ai_traces', 'audience'];

// What the API means by an empty value. Only these two IDs are known to the
// UI; names, descriptions and the list of profiles always come from /meta.
export const DEFAULT_AUDIENCE = 'balanced';
export const DEFAULT_TRACES = 'hidden';

/** The editable fields of a project, with missing ones as ''. */
export function settingsOf(project) {
  const out = {};
  for (const k of SETTING_KEYS) out[k] = project && project[k] != null ? String(project[k]) : '';
  return out;
}

/** Only the fields of `draft` that differ from `base`: the body of a PATCH. */
export function changedFields(base, draft) {
  const out = {};
  for (const k of SETTING_KEYS) if ((draft[k] ?? '') !== (base[k] ?? '')) out[k] = draft[k] ?? '';
  return out;
}

/**
 * The draft after the project changed on the server: fields the user has
 * not touched follow the server, edited ones keep the user's value.
 */
export function rebase(draft, oldBase, newBase) {
  const out = {};
  for (const k of SETTING_KEYS) out[k] = (draft[k] ?? '') === (oldBase[k] ?? '') ? newBase[k] ?? '' : draft[k];
  return out;
}

/**
 * The profile a project's `audience` stands for, out of the profiles /meta
 * lists: the named one; for an empty value the default one (or the first
 * listed when the server has no profile with the default ID). Null when the
 * ID is not listed, e.g. a profile the owner has removed.
 */
export function audienceOf(id, profiles) {
  const list = Array.isArray(profiles) ? profiles : [];
  if (id) return list.find((p) => p.id === id) || null;
  return list.find((p) => p.id === DEFAULT_AUDIENCE) || list[0] || null;
}

/** `ai_traces` with the empty value read as the default. */
export const tracesOf = (value) => value || DEFAULT_TRACES;
