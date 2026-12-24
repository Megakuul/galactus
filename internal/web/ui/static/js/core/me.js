// The logged-in user and what they may do. Set when the app is entered;
// the levels per project, account and node come from GET /shares.

import { signal } from './store.js';
import * as access from '../lib/access.js';

const NOTHING = { project: {}, account: {}, node: {} };

/** The `user` of GET /auth/state; null on a server without users. */
export const me = signal(null);
/** kind -> id -> {owner, level, grants}, as GET /shares answers. */
export const shares = signal(NOTHING);

export const can = (permission) => access.can(me.value, permission);
export const isAdmin = () => !me.value || me.value.role === 'admin';
/** Reaches every project, account and node: an administrator or a maintainer. */
export const seesAll = () => !me.value || access.reachesAll(me.value.role);
export const level = (kind, id) => access.levelOf(me.value, shares.value, kind, id);
export const mayUse = (kind, id) => access.reaches(level(kind, id), 'use');
export const mayManage = (kind, id) => access.reaches(level(kind, id), 'manage');
/** Whether the user may say who else has access: the owner and administrators. */
export const mayShare = (kind, id) => mayManage(kind, id) && (isAdmin() || shares.value[kind]?.[id]?.owner === me.value.id);
export const shareInfo = (kind, id) => shares.value[kind]?.[id] || null;

export function setShare(kind, id, info) {
  shares.set({ ...shares.value, [kind]: { ...shares.value[kind], [id]: info } });
}

export function forget() {
  me.set(null);
  shares.set(NOTHING);
}
