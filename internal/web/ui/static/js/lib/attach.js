// Names and kinds of attached files.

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
