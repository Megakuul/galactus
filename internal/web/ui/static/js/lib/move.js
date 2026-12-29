// What an exported project says about itself (internal/app/moveproject.go): a
// tar archive whose first file is project.json, so that the browser can show
// what is in it before anything is sent.

const FORMAT = 1;
const HEAD = 512; // of a file in a tar archive

const wrong = (why) => new Error(`This is no exported project${why ? `: ${why}` : ''}. Choose the file that "Export…" saved, its name ends in .galactus.tar.`);

/** Reads project.json from the start of a file (a Blob). */
export async function readExport(file) {
  const head = new TextDecoder('latin1').decode(await file.slice(0, HEAD).arrayBuffer());
  const text = (from, length) => head.slice(from, from + length).split('\0')[0].trim();
  if (text(0, 100) !== 'project.json') throw wrong();
  const size = parseInt(text(124, 12), 8);
  if (!(size > 0) || HEAD + size > file.size) throw wrong('it is cut off');
  let m;
  try { m = JSON.parse(await file.slice(HEAD, HEAD + size).text()); } catch { throw wrong('it cannot be read'); }
  if (!m || !m.project || !(m.format >= 1)) throw wrong();
  if (m.format > FORMAT) throw new Error(`A newer Galactus (${m.galactus || 'unknown version'}) wrote this file. Update this one first.`);
  const ideas = m.ideas || [];
  return {
    name: m.project.name || '', repo: m.project.github_repo || '', isolated: !!m.project.isolated, at: m.exported_at || '',
    branches: (m.branches || []).length, ideas: ideas.length, questions: (m.questions || []).length,
    // Those that would start by themselves.
    waiting: ideas.filter((i) => !i.started && !i.done && !i.hold).length,
  };
}

/** What stays behind, as sentences. */
export function staysBehind(look, runs = []) {
  const count = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
  const clusters = look.clusters && look.clusters.length ? look.clusters : runs;
  return [
    look.sessions ? `The conversations of ${count(look.sessions, 'session')}. What they committed is in the file, on branches.` : '',
    ...(look.unsaved || []).map((u) => u.packed ? `The files and commits of the packed session “${u.title || u.session_id}”. Resume it first to take its commits along.` : `${count(u.files, 'uncommitted file')} of the session “${u.title || u.session_id}”.`),
    look.secrets && look.secrets.length ? `The values of its secrets, to be entered again: ${look.secrets.join(', ')}.` : '',
    clusters.length ? `The application on ${clusters.join(', ')}. It goes on running there, and its data stays.` : '',
    'Your model accounts, machines and who the project is shared with.',
  ].filter(Boolean);
}
