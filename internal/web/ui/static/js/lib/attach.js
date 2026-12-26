// Names, kinds and sizes of attached files.

import { fmtBytes, fmtBytesOf } from './format.js';

/** The server takes a plain file name: no directories or control characters. */
export const safeName = (name) => String(name || '').replace(/[\\/\x00-\x1f\x7f]/g, '_').replace(/^\.+$/, '').slice(0, 200);

/** A name for something pasted that has none. */
export const pastedName = (type, now = Date.now()) => `pasted-${now}.${(String(type || '').split('/')[1] || 'bin').replace(/[^a-z0-9]/g, '') || 'bin'}`;

const TYPES = { png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp', avif: 'image/avif', svg: 'image/svg+xml' };

/** The type of a picture a browser can show, going by its name; '' for other files. */
export function imageType(name) {
  const m = /\.([a-z0-9]+)$/i.exec(name || '');
  return (m && Object.hasOwn(TYPES, m[1].toLowerCase()) && TYPES[m[1].toLowerCase()]) || '';
}

/** Why a file of size bytes is not even sent; '' when it may be. limit is /meta's upload_max_bytes. */
export function tooLarge(size, limit) {
  if (!limit || size <= limit) return '';
  const max = fmtBytes(limit);
  return `too large: it has ${fmtBytes(size) === max ? `a little more than ${max}` : fmtBytes(size)}, and at most ${max} can be attached`;
}

/** What stands beside a file on its way. */
export function progressText(sent, size, waiting = false) {
  if (waiting) return `reconnecting… ${fmtBytesOf(sent, size)}`;
  if (sent >= size) return 'almost done…';
  return `${Math.floor((sent / size) * 100)}% · ${fmtBytesOf(sent, size)}`;
}
