// Audit logs, as far as they can be worked out without a page.

/** Reads the result of an action as success, failure or neither. */
export function resultTone(result) {
  const t = String(result || '').toLowerCase();
  if (/\b(fail(ed|ure)?|errors?|denied|refused|forbidden|timed out|timeout|killed)\b/.test(t)) return 'danger';
  if (/^(ok|live|done|success|created|renamed|joined)\b|rolled back/.test(t)) return 'ok';
  return 'muted';
}

/** The actions that occur in the log, by name. */
export const auditActions = (entries) => [...new Set(entries.map((e) => e.action).filter(Boolean))].sort();

/** Whether an entry is of `action` ('' is any) and has `text` somewhere. */
export function matchAudit(e, action, text, project) {
  const q = text.trim().toLowerCase();
  return (!action || e.action === action)
    && (!q || [e.action, e.detail, e.result, project, e.automatic ? 'default branch' : e.session_id ? '' : 'you'].some((v) => String(v || '').toLowerCase().includes(q)));
}
