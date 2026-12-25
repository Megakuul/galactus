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

/** A name for a question, so that one sent twice is asked once. */
export const questionID = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, '0')).join('');

/**
 * Asks a side question, and asks it again when Galactus went down before the
 * answer was complete: it changes nothing, so it may be asked twice, but its
 * answer is written by the process that was asked.
 *
 * @param {(onEvent: (ev: object) => void) => Promise<void>} request
 * @param {(ev: object) => void} onEvent
 * @param {{pause: (ms: number) => Promise<void>, restart: () => void, tries?: number}} opts
 *   restart is called before the question is asked again
 */
export async function askUntilAnswered(request, onEvent, { pause, restart, tries = 5 }) {
  for (let i = 1; ; i++) {
    let ended = false;
    let failure = null;
    try {
      await request((ev) => { if (ev.done || ev.error) ended = true; onEvent(ev); });
    } catch (err) { failure = err; }
    if (ended) return;
    // An answer that is refused has a status; a connection that broke has none.
    if (failure && (failure.name === 'AbortError' || failure.status) || i >= tries) {
      if (failure) throw failure;
      return;
    }
    await pause(1500);
    restart();
  }
}
