// Settings > Cleanup: when finished sessions close by themselves, and which
// ones stay open and why.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { cleanupText, dayChoices, waitChoices } from '../lib/cleanup.js';
import { gbChoices } from '../lib/disk.js';
import { fmtBytes } from '../lib/format.js';
import { button, section, setting, select, toggle, skeleton, errorBox, note, toastError } from '../ui/kit.js';

export function cleanup(s) {
  const sec = section('Cleanup', { id: 'cleanup' });
  const body = h('div', { class: 'vstack gap-3' });
  const space = h('div', { hidden: true });
  sec.append(
    h('p', { class: 'st-lead' }, 'A session that is done is closed after a while. Closing deletes the caches of its agent at once, and its other files and working tree some days later. The conversation, the branch, the artifacts and work that is nowhere else stay. A session with undelivered work, an open question, a queued message or a running job stays open. Write to a closed session and it goes on.'),
    h('div', { class: 'vstack gap-3' }, body, space));

  const change = async (part) => {
    try { data.cleanup.set(await api.sessions.setCleanup(part)); } catch (err) { toastError(err); paint(); }
  };
  const wait = (key, title, hint, v) => {
    const el = select(waitChoices(v[key]), String(v[key]), { 'aria-label': title, disabled: !v.enabled });
    el.addEventListener('change', () => change({ [key]: Number(el.value) }));
    return setting(title, hint, el);
  };
  const folder = (v) => {
    const title = 'Files of closed sessions';
    const el = select(dayChoices(v.folder_days), String(v.folder_days), { 'aria-label': title });
    el.addEventListener('change', () => change({ folder_days: Number(el.value) }));
    return setting(title, 'When attached files, the working tree and the rest of a closed session are deleted.', el);
  };
  const paint = () => {
    const st = data.cleanup.value;
    if (!st) return;
    const v = st.settings;
    const kept = st.sessions.filter((x) => x.state === 'kept');
    fill(body,
      h('div', { class: 'list boxed st-group' },
        setting('Close finished sessions', 'Off, sessions stay until you close them.', toggle(v.enabled, (on) => change({ enabled: on }), 'Close finished sessions')),
        wait('idea_minutes', 'Done', 'After its check said that everything is done and nothing was left to deliver. Also ideas you left alone, once delivered.', v),
        wait('intervened_minutes', 'Ideas you took part in, not confirmed as done', 'After the last thing that happened, for example when you wrote a message in it.', v),
        wait('other_minutes', 'All others, not confirmed as done', 'After the last thing that happened.', v),
        folder(v)),
      kept.length ? h('div', { class: 'list boxed' }, kept.map((x) => {
        const sess = data.sessions.get(x.session_id);
        return h('a', { class: 'row', href: `/sessions/${x.session_id}` }, h('div', { class: 'row-body' },
          h('div', { class: 'row-title' }, sess ? data.sessionTitle(sess) : x.session_id), h('div', { class: 'row-sub' }, cleanupText(x))));
      })) : null);
  };
  const limit = (key, title, hint, v) => {
    const el = select(gbChoices(v[key]), String(v[key]), { 'aria-label': title });
    el.addEventListener('change', async () => {
      try { data.disk.set(await api.disk.configure({ [key]: Number(el.value) })); } catch (err) { toastError(err); paintDisk(); }
    });
    return setting(title, hint, el);
  };
  const paintDisk = () => {
    const d = data.disk.value;
    space.hidden = !d;
    if (!d) return;
    const further = d.further || [];
    const room = (x) => h('span', { class: 'muted' }, x.level === 'unknown' ? 'Unknown' : `${fmtBytes(x.free_bytes)} of ${fmtBytes(x.total_bytes)} free`);
    fill(space, h('div', { class: 'list boxed st-group' },
      setting('What uses the disks', 'By project and session, with what you can do about it.', button('Make room', { size: 'sm', icon: 'database', href: '/nodes/@server#disks' })),
      setting('Disk of the server', (further.length ? 'Where the database, the logs and part of the projects are.' : 'Where all sessions, projects and logs are.')
        + (d.no_reserve ? ' The reserve for the cleanup and the database is missing; it is made once about 1 GB more than the room sessions need is free.' : ''), room(d)),
      further.map((x) => setting(`Disk ${x.name}`, 'Holds repositories, sessions, working trees, caches or artifacts.', room(x))),
      limit('warn_gb', 'Warn below', `Every page of the console says so, and caches nobody uses are deleted${further.length ? ' on that disk. Files are moved to a disk with room well before' : ''}.`, d.settings),
      limit('stop_gb', 'Stop below', further.length ? 'On the first disk: no new session or idea starts. On the others: nothing new is put there. Sessions at work with files on it are told.' : 'No new session or idea starts, and those at work are told.', d.settings)));
  };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 4 })));
    try {
      data.cleanup.set(await api.sessions.cleanup());
      paint();
    } catch (err) {
      if (!s.alive) return;
      fill(body, api.isMissing(err) ? note('This server does not close sessions by itself.') : errorBox(err, load, 'The cleanup settings could not be loaded'));
    }
  };
  s.on(data.cleanup, paint);
  s.on(data.disk, paintDisk, { immediate: true });
  s.on(data.sessions, paint);
  data.need('sessions').catch(() => {});
  load();
  return sec;
}
