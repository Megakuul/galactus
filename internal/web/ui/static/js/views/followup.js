// Settings > Follow-up: sessions at rest are checked for what was asked for
// and not done.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { waitChoices } from '../lib/cleanup.js';
import { followUpText } from '../lib/followup.js';
import { section, setting, select, toggle, skeleton, errorBox, note, toastError } from '../ui/kit.js';

export function followUp(s) {
  const sec = section('Follow-up', { id: 'follow-up' });
  const body = h('div', { class: 'vstack gap-3' });
  sec.append(
    h('p', { class: 'st-lead' }, 'A session that came to rest is told to compare what you asked for with what is there, to do what is missing and to file the questions it only wrote down. One that failed, or that waits for a machine that is down, is told to go on, for about a day. You get a question only when three checks or that day did not finish it. This uses allowance of the session\'s account. An agent whose provider does not support this (Antigravity) is not asked: a Claude or Codex account looks at its session and finishes it if something is left, unless the project\'s settings say otherwise. Your answers to questions always reach the session, also while this is off.'),
    body);

  const change = async (part) => {
    try { data.followUps.set(await api.sessions.setFollowUps(part)); } catch (err) { toastError(err); paint(); }
  };
  const paint = () => {
    const st = data.followUps.value;
    if (!st) return;
    const v = st.settings;
    const wait = select(waitChoices(v.wait_minutes), String(v.wait_minutes), { 'aria-label': 'Check after', disabled: !v.enabled });
    wait.addEventListener('change', () => change({ wait_minutes: Number(wait.value) }));
    const list = st.sessions.filter((x) => x.state !== 'done');
    fill(body,
      h('div', { class: 'list boxed st-group' },
        setting('Check sessions at rest', 'Off, a session that stopped halfway stays that way until you look.', toggle(v.enabled, (on) => change({ enabled: on }), 'Check sessions at rest')),
        setting('Check after', 'How long nothing happened in it. Later checks of the same session wait longer.', wait)),
      v.enabled && list.length ? h('div', { class: 'list boxed' }, list.map((x) => {
        const sess = data.sessions.get(x.session_id);
        return h('a', { class: 'row', href: `/sessions/${x.session_id}` }, h('div', { class: 'row-body' },
          h('div', { class: 'row-title' }, sess ? data.sessionTitle(sess) : x.session_id), h('div', { class: 'row-sub is-full' }, followUpText(x))));
      })) : null);
  };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 2 })));
    try {
      data.followUps.set(await api.sessions.followUps());
      paint();
    } catch (err) {
      if (!s.alive) return;
      fill(body, api.isMissing(err) ? note('This server does not check sessions by itself.') : errorBox(err, load, 'The follow-up settings could not be loaded'));
    }
  };
  s.on(data.followUps, paint);
  s.on(data.sessions, paint);
  data.need('sessions').catch(() => {});
  load();
  return sec;
}
