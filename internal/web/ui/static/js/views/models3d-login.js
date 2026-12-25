// The way back from the login at the service for 3D models. It hands on the code
// the service put into the address, once, and leads to the settings.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import { button, errorBox, toast, skeleton } from '../ui/kit.js';

const SECTION = '/settings#integrations';

export function mount(root, params, ctx) {
  ctx.setTitle('Log in');
  const { code, state, error, error_description: why } = params.query;
  // The code is good for one try and must not stay in the history.
  history.replaceState(null, '', location.pathname);
  const body = h('div', null, skeleton({ rows: 2 }));
  fill(root, h('div', { class: 'page' }, h('div', { class: 'page-inner narrow' }, h('div', { class: 'page-head' }, h('h1', null, 'Login for 3D models')), body)));
  let alive = true;
  const back = () => ctx.navigate(SECTION, { replace: true });
  const failed = (err) => fill(body, errorBox(err, null, 'The login was not completed'), h('div', { class: 'st-card-foot' }, button('Back to the settings', { onclick: back })));
  if (!state) { failed(new Error('This page only takes what the service sends back. Begin in the settings.')); return { dispose() {} }; }
  api.integrations.finishModels3DLogin(error ? { state, error: why || error } : { state, code: code || '' }).then((res) => {
    if (!alive) return;
    toast(`Logged in to ${res.models3d.service}`, { tone: 'ok' });
    back();
  }, (err) => { if (alive) failed(err); });
  return { dispose() { alive = false; } };
}
