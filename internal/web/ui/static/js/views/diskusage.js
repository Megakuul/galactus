// What uses the server's disks, for Settings > About and Fleet > This server.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import { busy, button, errorBox, setting, skeleton, timeEl, toast, toastError } from '../ui/kit.js';
import { cleanedText, usageRows } from '../lib/disk.js';

/** What uses the disks of the server, and the button that cleans the caches. */
export function diskUsage(s, title = 'What uses the disk') {
  const box = h('div', { class: 'st-disk', hidden: true });
  let timer;
  s.add(() => clearTimeout(timer));
  const clean = button('Clean caches now', { icon: 'trash', size: 'sm', onclick: () => busy(clean, async () => {
    try {
      toast(cleanedText(await api.disk.clean()), { tone: 'ok' });
      await load(true);
    } catch (err) { toastError(err); }
  }) });
  const paint = (u) => {
    const rows = usageRows(u);
    fill(box, h('div', { class: 'list boxed st-group' },
      setting(title, rows.length ? ['Measured ', timeEl(u.measured_at), u.measuring ? ', measuring again' : ''] : 'Being measured', clean),
      rows.length ? rows.map((r) => setting(r.title, r.hint, h('span', { class: 'muted st-size' }, r.size))) : skeleton({ rows: 5 })));
  };
  const load = async (refresh) => {
    clearTimeout(timer);
    try {
      const u = await api.disk.usage(refresh);
      if (!s.alive) return;
      box.hidden = false;
      paint(u);
      if (u.measuring) timer = setTimeout(() => load(false), 2000);
    } catch (err) {
      if (s.alive && !api.isMissing(err)) { box.hidden = false; fill(box, errorBox(err, () => load(false), 'The use of the disk could not be read')); }
    }
  };
  load(false);
  return box;
}
