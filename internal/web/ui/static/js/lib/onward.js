// What "Go on your own" says about itself, as text (core.Onward).

import { fmtClock, isZeroTime, plural } from './format.js';
import { autoText } from './auto-ideas.js';

/** Where it stands: {text, tone}. `mayFix`: the user may change the server's settings. */
export function onwardState(o, now = Date.now()) {
  if (!o.enabled) return { text: 'Switched off. Nothing happens here that nobody asked for.', tone: 'muted' };
  if (!o.auto_start && o.state !== 'finished') return { text: 'It waits: ideas do not start by themselves on this server. It needs that switch too.', tone: 'warning', needsAuto: true };
  switch (o.state) {
    case 'looking': return { text: 'It is using the project and deciding what comes next.', tone: 'ok' };
    case 'building': return { text: 'Its ideas come first now. When they are built, it looks at the result and begins the next round.', tone: 'ok' };
    case 'answers': return { text: `It waits for you: ${o.reason}.`, tone: 'warning' };
    case 'later': return { text: `Its last round had nothing to build. It looks again from ${fmtClock(o.at, now)}.`, tone: 'muted' };
    case 'finished': return { text: o.preset === 'build' ? 'Everything you wanted is there, it says. It looks again when you ask for it, or change your wish or the list.' : 'Nothing more is needed, it says. It looks again when you ask for it or when the project changes.', tone: 'ok' };
    case 'stuck': return { text: `It stopped: ${o.reason}. Look into their sessions below, or have it try again.`, tone: 'warning' };
    case 'due': {
      const w = o.waits;
      if (!w || w.state === 'next') return { text: 'The next round starts in a moment.', tone: 'ok' };
      if (w.state === 'queued') return { text: `The next round starts when there is room${w.reason ? `: ${w.reason}` : ''}.`, tone: 'muted' };
      if (w.state === 'capacity') return { text: `The next round waits for allowance: ${autoText(w, now)}.`, tone: 'muted' };
      return { text: `The next round cannot start: ${w.reason || w.state}${w.at && !isZeroTime(w.at) ? ` (next try ${fmtClock(w.at, now)})` : ''}.`, tone: 'warning' };
    }
  }
  return { text: '', tone: 'muted' };
}

/** The ways it can go on (core.OwnPreset), as they are offered. */
export const PRESETS = [
  { value: 'build', title: 'Build it', text: 'You say in a few words what you want: it works out the rest, asks only if something is really unclear, and builds until all of it is there.' },
  { value: 'polish', title: 'Polish it', text: 'It is very good already: only small things get nicer or faster, features and look stay, and it stops when nothing is worth it.' },
  { value: 'free', title: 'Free hand', text: 'It decides itself what helps most, improvements and new features in turn.' },
];

export const presetTitle = (v) => PRESETS.find((p) => p.value === v)?.title || '';

/** What switching it on means, by preset. */
export function presetMeans(v) {
  if (v === 'build') return 'Raincall makes a list of what a finished version has to do, builds it piece by piece without asking for each, and is done when everything on it works. You can change the list at any time.';
  if (v === 'polish') return 'Raincall uses the project closely and makes small things better that you notice, each compared before and after. Nothing is rebuilt and nothing big is added.';
  return 'Raincall uses the project, finds what holds it back, thinks of improvements and new features and builds them without asking for each. It asks you only about what is controversial.';
}

/** An entry of the list of what is needed: [label, tone]. */
export function needState(n, ideas = []) {
  if (n.dropped) return [n.dropped === 'user' ? 'Not needed, you said' : 'Not needed', 'muted'];
  if (n.has) return ['Works', 'ok'];
  const at = ideas.filter((i) => (i.needs || []).includes(n.id)).map((i) => i.state);
  if (at.some((s) => ['working', 'asking', 'pull-request'].includes(s))) return ['Being built', 'ok'];
  if (at.includes('planned')) return ['Planned', 'muted'];
  if (at.includes('done')) return ['Built, not looked at yet', 'muted'];
  return ['Missing', 'muted'];
}

/** The list without what was taken off, that, and how much of it works. */
export function needGroups(needs = []) {
  const list = needs.filter((n) => !n.dropped);
  return { list, gone: needs.filter((n) => n.dropped), works: list.filter((n) => n.has).length };
}

export const OWN_STATE = {
  planned: ['Planned', 'muted'], held: ['Kept for later', 'muted'], working: ['Being built', 'ok'], asking: ['Asks you', 'warning'],
  'pull-request': ['Pull request opened', 'warning'], done: ['Delivered', 'ok'], stopped: ['Not delivered', 'muted'], moved: ['Moved', 'muted'],
  refused: ['Not wanted', 'muted'], undoing: ['Being undone', 'ok'], 'undo-failed': ['Not undone', 'warning'], undone: ['Undone', 'muted'],
};

/** The ideas in the groups they are shown in. */
export function ownGroups(ideas) {
  const of = (...states) => ideas.filter((i) => states.includes(i.state));
  return [
    { id: 'undo', title: 'To be undone', ideas: of('undoing', 'undo-failed') },
    { id: 'now', title: 'Planned and being built', ideas: of('working', 'asking', 'pull-request', 'planned', 'held') },
    { id: 'done', title: 'Done', ideas: of('done') },
    { id: 'gone', title: 'Not wanted, not proposed again', ideas: of('refused', 'undone') },
    { id: 'rest', title: 'Came to nothing', ideas: of('stopped', 'moved') },
  ].filter((g) => g.ideas.length);
}

/** What the user can do about an idea: 'refuse', 'undo', 'allow', 'keep'. */
export function ownActions(state) {
  if (['planned', 'held', 'working', 'asking', 'pull-request', 'stopped'].includes(state)) return ['refuse'];
  if (state === 'done') return ['undo'];
  if (state === 'undo-failed') return ['keep', 'undo'];
  return state === 'refused' || state === 'undone' ? ['allow'] : [];
}

/** What became of an idea that came to nothing, or whose undoing did. */
export function ownOutcome(i) {
  if (i.state === 'undoing') return 'It is in the product until its session has delivered that. If it opened a pull request, that is once you merge it.';
  const said = i.said ? ` ${i.session_id || i.undo_session ? 'Its session: ' : ''}${i.said}` : '';
  if (i.state === 'undo-failed') return `It is still in the product: nothing was delivered that undoes it.${said}`;
  return i.state === 'stopped' ? said.trim() : '';
}

/** An idea's text without its title. */
export function ownBody(idea) {
  const text = idea.text.trim();
  const cut = text.indexOf('\n');
  return cut < 0 ? (text.length > idea.title.length ? text : '') : text.slice(cut).trim();
}

/** One line for all of it: "3 delivered, 1 planned, 2 rounds". */
export function onwardSummary(o) {
  const n = (s) => o.ideas.filter((i) => s.includes(i.state)).length;
  const parts = [[n(['done']), 'delivered'], [n(['working', 'asking', 'pull-request']), 'being built'], [n(['planned']), 'planned'], [n(['undoing', 'undo-failed']), 'to be undone'], [n(['refused', 'undone']), 'not wanted']]
    .filter(([k]) => k).map(([k, what]) => `${k} ${what}`);
  if (o.rounds.length) parts.push(plural(o.rounds.length, 'round'));
  return parts.join(', ');
}
