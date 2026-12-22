// Which project the project chat opens on.

/**
 * The project asked for, else the one the screen at `path` is about, else
 * the one asked about last, else the first. '' when there is none.
 */
export function chatProject({ wanted, path, sessions, projects, last }) {
  const known = (id) => (id && projects.some((p) => p.id === id) ? id : '');
  let here = '';
  const m = /^\/(projects|sessions)\/([^/]+)/.exec(path || '');
  if (m) {
    const id = decodeURIComponent(m[2]);
    here = m[1] === 'projects' ? id : (sessions.find((x) => x.id === id) || {}).project_id;
  }
  return known(wanted) || known(here) || known(last) || (projects[0] ? projects[0].id : '');
}
