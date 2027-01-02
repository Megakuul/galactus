// Settings: what applies to the whole installation. For administrators; what
// is somebody's own is in views/profile.js.

import { h, mount as fill } from '../core/dom.js';
import { backupTag } from '../lib/backups.js';
import { fmtBytes } from '../lib/format.js';
import * as data from '../core/data.js';
import { SETTINGS_SECTIONS } from '../lib/settings.js';
import { can } from '../core/me.js';
import { diskRoom, diskUsage } from './diskusage.js';
import { users } from './users.js';
import { guard } from './guard.js';
import { integrations } from './integrations.js';
import { backups } from './backups.js';
import { rules } from './rules.js';
import { checks } from './checks.js';
import { cleanup } from './cleanup.js';
import { followUp } from './followup.js';
import { settingsPage } from './settings-page.js';
import { tag, skeleton, errorBox, section, copyField } from '../ui/kit.js';

export function mount(root, _params, ctx) {
  return settingsPage(root, ctx, {
    path: '/settings',
    title: 'Settings',
    sub: ['This installation, for everybody who uses it. What is only yours is in your ', h('a', { href: '/profile' }, 'profile'), '.'],
    sections: SETTINGS_SECTIONS,
    build: { users, guard, integrations, rules, checks, backups, 'follow-up': followUp, cleanup, about },
  });
}

// ------------------------------------------------------------------ about

function about(s) {
  const sec = section('About', { id: 'about' });
  const body = h('div', { class: 'st-about' });
  sec.append(body);
  const brand = h('div', { class: 'st-brand' },
    h('img', { src: new URL('../../icons/icon-192.png', import.meta.url).href, alt: '', width: 48, height: 48 }),
    h('div', { class: 'grow' }, h('div', { class: 'st-brand-name' }, 'Raincall'), h('div', { class: 'muted small' }, 'A console for a fleet of coding agents and the machines they run on.')));

  s.watch([data.meta, data.stateOf('meta')], (meta, st) => {
    if (st.status === 'error') { fill(body, brand, errorBox(st.error, () => data.need('meta').catch(() => {}), 'Server details could not be loaded')); return; }
    if (!meta) { fill(body, brand, h('div', { class: 'list boxed' }, skeleton({ rows: 3 }))); return; }
    const backups = backupTag(meta);
    const row = (name, value) => h('div', { class: 'st-kv' }, h('dt', { class: 'label' }, name), h('dd', null, value));
    fill(body, brand,
      h('dl', { class: 'list boxed st-group st-kvs' },
        row('Server version', tag(meta.version || 'unknown')),
        row('Preview domain', meta.preview_domain ? h('span', { class: 'mono' }, meta.preview_domain) : h('span', { class: 'faint' }, 'Previews are disabled')),
        meta.upload_max_bytes ? row('Largest upload', fmtBytes(meta.upload_max_bytes)) : null,
        meta.reauth_seconds ? row('Passkey confirmation lasts', `${Math.max(1, Math.round(meta.reauth_seconds / 60))} min`) : null,
        row('Integrations', h('div', { class: 'hstack wrap st-tags' },
          meta.github_configured === undefined ? null : meta.github_configured ? tag('GitHub on', { tone: 'ok', icon: 'branch' }) : tag('GitHub not connected', { icon: 'branch' }),
          h('a', { href: '/settings#backups' }, tag(backups.text, { tone: backups.tone, icon: 'database' })),
          meta.discord_enabled ? tag('Discord on', { tone: 'ok', icon: 'discord' }) : tag('Discord off', { icon: 'discord' })))),
      h('p', { class: 'st-foot' }, 'This console is called Raincall. Its commands, services and files are called galactus. The photographs show rain frogs of southern Africa. ', h('a', { href: '/credits' }, 'Who took them'), '.'),
      meta.node_url ? h('div', { class: 'st-node' }, h('span', { class: 'label' }, 'Node URL'), copyField(meta.node_url, { label: 'Copy node URL' }), h('p', { class: 'st-foot' }, 'The address machines use to join the fleet.')) : null);
  });
  data.need('meta').catch(() => {});
  if (can('instance.manage')) sec.append(h('h3', { class: 'st-disk-title' }, 'What uses the disks'), diskRoom(s), diskUsage(s));
  return sec;
}
