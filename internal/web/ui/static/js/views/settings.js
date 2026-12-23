// Settings: what applies to the whole installation. For administrators; what
// is somebody's own is in views/profile.js.

import { h, mount as fill } from '../core/dom.js';
import { fmtBytes } from '../lib/format.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { SETTINGS_SECTIONS } from '../lib/settings.js';
import { cleanedText, usageRows } from '../lib/disk.js';
import { users } from './users.js';
import { integrations } from './integrations.js';
import { cleanup } from './cleanup.js';
import { settingsPage } from './settings-page.js';
import { busy, button, tag, timeEl, setting, skeleton, errorBox, section, toast, toastError, copyField } from '../ui/kit.js';

export function mount(root, _params, ctx) {
  return settingsPage(root, ctx, {
    path: '/settings',
    title: 'Settings',
    sub: ['This installation, for everybody who uses it. What is only yours is in your ', h('a', { href: '/profile' }, 'profile'), '.'],
    sections: SETTINGS_SECTIONS,
    build: { users, integrations, cleanup, about },
  });
}

// ------------------------------------------------------------------ about

function about(s) {
  const sec = section('About', { id: 'about' });
  const body = h('div', { class: 'st-about' });
  sec.append(body);
  const brand = h('div', { class: 'st-brand' },
    h('img', { src: new URL('../../icons/icon.svg', import.meta.url).href, alt: '', width: 40, height: 40 }),
    h('div', { class: 'grow' }, h('div', { class: 'st-brand-name' }, 'Galactus'), h('div', { class: 'muted small' }, 'A console for a fleet of coding agents and the machines they run on.')));

  s.watch([data.meta, data.stateOf('meta')], (meta, st) => {
    if (st.status === 'error') { fill(body, brand, errorBox(st.error, () => data.need('meta').catch(() => {}), 'Server details could not be loaded')); return; }
    if (!meta) { fill(body, brand, h('div', { class: 'list boxed' }, skeleton({ rows: 3 }))); return; }
    const row = (name, value) => h('div', { class: 'st-kv' }, h('dt', { class: 'label' }, name), h('dd', null, value));
    fill(body, brand,
      h('dl', { class: 'list boxed st-group st-kvs' },
        row('Server version', tag(meta.version || 'unknown')),
        row('Preview domain', meta.preview_domain ? h('span', { class: 'mono' }, meta.preview_domain) : h('span', { class: 'faint' }, 'Previews are disabled')),
        meta.upload_max_bytes ? row('Largest upload', fmtBytes(meta.upload_max_bytes)) : null,
        meta.reauth_seconds ? row('Passkey confirmation lasts', `${Math.max(1, Math.round(meta.reauth_seconds / 60))} min`) : null,
        row('Integrations', h('div', { class: 'hstack wrap st-tags' },
          meta.github_configured === undefined ? null : meta.github_configured ? tag('GitHub on', { tone: 'ok', icon: 'branch' }) : tag('GitHub not connected', { icon: 'branch' }),
          meta.backup_configured ? tag('Backups on', { tone: 'ok', icon: 'database' }) : tag('Backups not set up', { icon: 'database' }),
          meta.discord_enabled ? tag('Discord on', { tone: 'ok', icon: 'discord' }) : tag('Discord off', { icon: 'discord' })))),
      meta.node_url ? h('div', { class: 'st-node' }, h('span', { class: 'label' }, 'Node URL'), copyField(meta.node_url, { label: 'Copy node URL' }), h('p', { class: 'st-foot' }, 'The address machines use to join the fleet.')) : null);
  });
  data.need('meta').catch(() => {});
  sec.append(diskUsage(s));
  return sec;
}

/** What uses the server's disk, and the button that cleans the caches. */
function diskUsage(s) {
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
      setting('What uses the server\'s disk', rows.length ? ['Measured ', timeEl(u.measured_at), u.measuring ? ', measuring again' : ''] : 'Being measured', clean),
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
