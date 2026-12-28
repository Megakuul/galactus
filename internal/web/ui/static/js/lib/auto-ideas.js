// What the automatic start of ideas says about itself, as text.

import { fmtClock, isZeroTime } from './format.js';

/** "30 minutes", "1 hour", "2 days" */
export function waitText(minutes) {
  const n = (v, unit) => `${v} ${unit}${v === 1 ? '' : 's'}`;
  if (!minutes) return 'at once';
  if (minutes % 1440 === 0) return n(minutes / 1440, 'day');
  if (minutes % 60 === 0) return n(minutes / 60, 'hour');
  return n(minutes, 'minute');
}

/** One line on where an idea stands: a core.AutoIdea, or null. */
export function autoText(a, now = Date.now()) {
  if (!a) return '';
  const by = a.stand_in ? `, ${a.stand_in}` : '';
  const at = a.at && !isZeroTime(a.at) ? fmtClock(a.at, now) : '';
  switch (a.state) {
    case 'held': return 'kept for later';
    case 'editing': return 'does not start while it is being edited';
    case 'after': return 'starts by itself once nothing comes before it';
    case 'unsorted': return 'does not start by itself: needs a project';
    case 'resting': return `starts by itself after ${at}${by}`;
    case 'capacity': return `${a.reason}${at ? `, probably from ${at}` : ''}`;
    case 'queued': return `starts by itself when the ones before it are done${a.reason ? `: ${a.reason}` : ''}${by}`;
    case 'next': return `starts by itself in a moment${by}`;
    case 'blocked': return `does not start by itself: ${a.reason}${at ? ` (next try ${at})` : ''}`;
  }
  return '';
}

/**
 * What happens to an idea that is written down now, for the box it is written
 * in: [the point, the rest]. `st` is null until it is known.
 */
export function ideaDest(st, projectID) {
  if (!st) return ['Written down', ', not sent to an agent.'];
  if (!st.settings.enabled) return ['Kept for later', '. No agent works on it until you start a session from it.'];
  if (!projectID) return ['Kept for later', '. It does not start by itself while it is in no project.'];
  const wait = st.settings.wait_minutes;
  return ['Starts by itself', ` ${wait ? `after ${waitText(wait)}` : 'soon'}, when an account has allowance to spare, unless you choose “Keep for later” in the project.`];
}

/** The state of the whole thing, for the bar above the ideas. */
export function autoSummary(st) {
  if (!st) return '';
  const { enabled, wait_minutes: wait, reserve_percent: reserve } = st.settings;
  if (!enabled) return 'Ideas wait until you start them.';
  const when = wait ? `after ${waitText(wait)}` : 'at once';
  const working = st.working ? ` ${st.working} working now.` : '';
  return `Ideas in a project start by themselves ${when}, while an account has more than your ${reserve}% reserve left.${working}`;
}

/** Whether an editor holds something else than the idea: its text, what names its files, or the ideas before it. */
export function ideaChanged(idea, text, refs, after = idea.after || []) {
  const first = idea.after || [];
  if (after.length !== first.length || after.some((id) => !first.includes(id))) return true;
  const had = (idea.files || []).map((f) => `idea:${idea.id}/${f.name}`);
  return text.trim() !== idea.text || refs.length !== had.length || refs.some((r) => !had.includes(r));
}

/** Why an idea cannot be changed. opening: nothing was typed yet. */
export function editFailed(err, opening = false) {
  const lost = opening ? '' : ' Your changes are not saved';
  if (err.status === 409) return `An agent has started on this idea meanwhile.${lost && `${lost}: copy the text and send it to the session.`}`;
  if (err.status === 404 && !/file/.test(err.message)) return `This idea was removed meanwhile.${lost && `${lost}: copy the text if you still need it.`}`;
  return err.message;
}
