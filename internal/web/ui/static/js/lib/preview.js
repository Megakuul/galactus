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
  if (now === 'control' || now === 'view') return { state: now, text: now === 'control' ? 'Watch and operate this machine’s screen, live.' : 'Watch this machine’s screen, live. Its owner has not allowed to operate it.' };
  if (!now) return { state: 'old', text: 'The helper on this machine is too old for a live screen. It updates itself.' };
  return { state: 'off', text: 'Its owner has not allowed to watch it live. They allow it on the machine itself (control instead of view to operate it too):', command: 'galactus-node config --live-screen=view' };
}
