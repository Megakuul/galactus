// Which project somebody had to do with last: the order of every list of
// projects to go to or to choose from. Pure.

/** The mark (core/seen.js) that says when a person last had to do with a project. */
export const usedMark = (projectID) => `p:${projectID}`;

/**
 * When a person last had to do with each project, as ID -> epoch ms: they
 * opened it or a session of it, or did something in it. What agents and
 * Galactus do by themselves does not count, nor does a screen that is merely
 * on: the order is the person's own and holds still while sessions work. For a
 * project without a mark (from before there were any) the sessions they looked
 * at tell.
 * @param {{projects, sessions, ideas}} d arrays
 * @param {Record<string,string>} marks what the person has seen
 * @param {string[]} ids whose ideas are theirs; '' stands for those from Discord
 */
export function lastUsed(d, marks, ids) {
  const used = new Map();
  const add = (id, time) => { const t = Date.parse(time); if (id && t > (used.get(id) || 0)) used.set(id, t); };
  for (const p of d.projects) add(p.id, marks[usedMark(p.id)]);
  // What they saw of a session also grows while an agent works in front of them.
  for (const s of d.sessions) if (!marks[usedMark(s.project_id)]) add(s.project_id, marks[s.id]);
  for (const i of d.ideas) if (i.source !== 'galactus' && ids.includes(i.user_id || '')) add(i.project_id, i.created_at);
  return used;
}

// Not what somebody does in a project: how the disks are kept, and what the
// console sends by itself while an editor or a side question is open.
const ASIDE = /^\/(disk|me|projects\/import)\b|\/editing$|\/asides\/[^/]+$/;
/**
 * The project a request that changed something was about, '' for none.
 * @param {string} path below /api/v1
 * @param {object} body
 * @param {Record<string, (id: string) => {project_id: string}|undefined>} find by the collection in the path
 */
export function projectOf(path, body, find) {
  if (ASIDE.test(path)) return '';
  if (body && body.project_id) return body.project_id;
  const project = /\/projects\/([^/?]+)/.exec(path);
  if (project) return decodeURIComponent(project[1]);
  const [, kind, id] = /^\/(\w+)\/([^/?]+)/.exec(path) || [];
  return (kind && find[kind] && find[kind](decodeURIComponent(id))?.project_id) || '';
}

/** The one used last first; one never used counts from when it was created. */
export function recentFirst(projects, used) {
  const at = (p) => used.get(p.id) || Date.parse(p.created_at) || 0;
  return [...projects].sort((a, b) => at(b) - at(a) || String(a.name || '').localeCompare(String(b.name || '')));
}
