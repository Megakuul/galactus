// The settings of a project as the settings form sees them: which fields
// there are, what the empty values mean, what changed and how a live update
// meets a half-edited form. Pure, so it can be tested without a browser.

/**
 * The fields PATCH /projects/{id} takes (docs/API.md, Revisions 4 and 7), and
 * `isolation`, which stands for `isolated` and `accounts`: see isolationOf.
 */
export const SETTING_KEYS = ['name', 'default_agent', 'account_id', 'ai_traces', 'audience', 'delivery', 'auto_push', 'stand_in', 'isolation'];

// What the API means by an empty value. Only these two IDs are known to the
// UI; names, descriptions and the list of profiles always come from /meta.
export const DEFAULT_AUDIENCE = 'balanced';
export const DEFAULT_TRACES = 'hidden';
export const DEFAULT_DELIVERY = 'push';

/** Whether a project pushes by itself: `auto_push` with the empty value read as on. */
export const autoPushes = (value) => value !== 'off';

/**
 * Who does the work that starts by itself in a project whose agent may not
 * (`stand_in`); the empty value is the first.
 */
export const STAND_INS = [
  { id: 'auto', label: 'Claude or Codex', hint: 'Whichever account has the most left.' },
  { id: 'claude', label: 'Claude', hint: 'Only a Claude account.' },
  { id: 'codex', label: 'Codex', hint: 'Only a Codex account.' },
  { id: 'off', label: 'Nobody', hint: 'Ideas wait until you start them. You are asked about a session that stopped too early.' },
];
export const standInOf = (value) => value || 'auto';

/** Which accounts may work on a project, as one value: '' for all, else 'only:' and the IDs. */
export const isolationOf = (isolated, accounts) => (isolated ? `only:${[...(accounts || [])].sort().join(',')}` : '');
/** The account IDs of such a value; null when it does not limit them. */
export const isolatedTo = (value) => (value ? value.slice(5).split(',').filter(Boolean) : null);
/** Whether a project may be worked on with an account. */
export const allowsAccount = (project, id) => !project || !project.isolated || (project.accounts || []).includes(id);

/** The body of a PATCH for changed fields. */
export function patchBody(fields) {
  const { isolation, ...body } = fields;
  if (isolation === undefined) return body;
  return { ...body, isolated: isolation !== '', accounts: isolatedTo(isolation) || [] };
}

/** The editable fields of a project, with missing ones as ''. */
export function settingsOf(project) {
  const out = {};
  for (const k of SETTING_KEYS) out[k] = k === 'isolation' ? isolationOf(project?.isolated, project?.accounts) : project && project[k] != null ? String(project[k]) : '';
  return out;
}

/** Only the fields of `draft` that differ from `base`; patchBody makes them the body of a PATCH. */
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

/**
 * What to say beside the switch for the Assisted-by line about the projects
 * that leave it out because they hide AI traces: {text, hiding}, or null when
 * none does.
 */
export function assistedNote(projects) {
  const all = (projects || []).filter((p) => !p.archived);
  const hiding = all.filter((p) => tracesOf(p.ai_traces) !== 'visible');
  if (!hiding.length) return null;
  const where = hiding.length < all.length ? `${hiding.length} of your ${all.length} projects`
    : all.length === 1 ? 'your only project' : `all ${all.length} of your projects`;
  return { hiding, text: `No effect in ${where}, because AI traces are hidden there. That is the default for every project. To get the line, set AI traces to Visible in the project's settings; agents are then named as co-authors too.` };
}

/** `delivery` with the empty value read as the default: finished work is pushed to the default branch. */
export const deliveryOf = (value) => value || DEFAULT_DELIVERY;

// ----------------------------------------------------------- project mark

/**
 * The letters a project without an icon is shown with: the initials of its
 * first two words ("Orbit Notes", "orbit-notes" and "OrbitNotes" are "ON"),
 * one letter for a single word, "?" for no name. Never more than `max`.
 */
export function projectInitials(name, max = 2) {
  const words = String(name || '')
    // A capital after a lower-case letter or digit starts a word.
    .replace(/([\p{Ll}\p{N}])(\p{Lu})/gu, '$1 $2')
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);
  if (!words.length) return '?';
  return words.slice(0, Math.max(1, max)).map((w) => Array.from(w)[0].toLocaleUpperCase()).join('');
}

// Hues for the initials tile. Evenly spread, so that two projects rarely
// look alike; the tile is a tint with a letter on it, never a status.
export const PROJECT_HUES = [252, 282, 318, 352, 22, 48, 96, 152, 182, 212];

/**
 * The hue of a project's initials tile, derived from its ID (or, without
 * one, its name): the same project has the same colour everywhere and after
 * every reload.
 */
export function projectHue(key) {
  // FNV-1a, 32 bit.
  let hash = 0x811c9dc5;
  for (const ch of String(key || '')) {
    hash ^= ch.codePointAt(0);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return PROJECT_HUES[hash % PROJECT_HUES.length];
}
