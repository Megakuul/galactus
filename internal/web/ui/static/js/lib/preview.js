// What a preview is called. Port 1 is no port: it stands for a screen (see
// proto.ScreenPort), of a job's own display or of the machine itself.

export const SCREEN_PORT = 1;
export const isScreen = (port) => port === SCREEN_PORT;

export function previewName(p, node) {
  if (!isScreen(p.port)) return `Port ${p.port} on ${node}`;
  return p.job_id ? `Live screen of a program on ${node}` : `Screen of ${node}`;
}

/** What to say about the real screen of a machine: {state, text, command}. */
export function liveScreen(caps) {
  const now = caps.live_screen || '';
  const input = caps.os === 'linux'; // elsewhere there is only the picture
  if (now === 'control' && input) return { state: now, text: 'Watch and operate this machine’s screen, live.' };
  if (now === 'control' || now === 'view') return { state: 'view', text: `Watch this machine’s screen, live. ${input ? 'Its owner has not allowed to operate it.' : `Operating it from here is not possible on ${caps.os === 'darwin' ? 'macOS' : 'Windows'} yet.`}` };
  if (!now) return { state: 'old', text: 'The helper on this machine is too old for a live screen. It updates itself.' };
  return { state: 'off', text: `Its owner has not allowed to watch it live. They allow it on the machine itself${input ? ' (control instead of view to operate it too)' : ''}:`, command: 'galactus-node config --live-screen=view' };
}
