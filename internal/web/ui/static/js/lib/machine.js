// The address field of "Let this server install it".

const HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/;

/** "user@host:port" with user and port optional. */
export function loginOf(text) {
  const m = /^(?:([^@]*)@)?(.*?)(?::(\d+))?$/.exec(text.trim());
  // More than one colon is an IPv6 address, which has no port here.
  if ((text.match(/:/g) || []).length > 1) {
    const at = text.lastIndexOf('@');
    return { user: at < 0 ? 'root' : text.slice(0, at).trim(), host: text.slice(at + 1).trim(), port: 22 };
  }
  return { user: m[1] || 'root', host: m[2], port: m[3] ? Number(m[3]) : 22 };
}

/** Why `text` is no address to log in to, or ''. */
export function hostProblem(text) {
  const { user, host, port } = loginOf(text);
  if (!host) return 'Enter the address of the machine.';
  if (!HOST.test(host) && !/^[0-9a-fA-F]*(:[0-9a-fA-F]*){2,}$/.test(host)) return 'That is not a host name or IP address.';
  if (!/^[a-z_][a-z0-9_-]{0,31}$/.test(user)) return 'That is not a user name.';
  if (port < 1 || port > 65535) return 'The port must be between 1 and 65535.';
  return '';
}

/** What of `name` can be a host name. */
export function machineName(name) {
  return (name || '').replace(/[^A-Za-z0-9-]/g, '').replace(/^-+/, '').slice(0, 63).replace(/-+$/, '');
}

const UNFINISHED = ['installing', 'interrupted', 'failed'];

/**
 * The installation to show outside its dialog: the latest one of a role that
 * runs or did not end well. Not once it was dismissed, nor when the machine
 * got there another way (`present`: names and addresses that are there).
 */
export function openInstall(installs, role, dismissed = '', present = []) {
  const last = (installs || []).find((m) => (m.role || 'fleet') === (role || 'fleet'));
  if (!last || !UNFINISHED.includes(last.state)) return null;
  if (last.state === 'installing') return last;
  const there = present.some((p) => p === last.host || p.toLowerCase() === last.name.toLowerCase());
  return last.id === dismissed || there ? null : last;
}

/** Drops what a follower has seen already from a log that is sent from its start again. */
export function resumeLog(onChunk) {
  let seen = 0;
  let at = 0;
  return {
    restart() { at = 0; },
    push(chunk) {
      const fresh = chunk.slice(Math.max(0, seen - at));
      at += chunk.length;
      if (!fresh) return;
      seen = at;
      onChunk(fresh);
    },
  };
}
