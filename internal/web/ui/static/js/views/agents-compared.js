// What each agent can do: a table with the reason for every gap.

import { h, icon } from '../core/dom.js';
import { agentShort } from '../lib/format.js';
import { compare, REASON, STATE } from '../lib/features.js';
import { avatar, section, tag } from '../ui/kit.js';

const mark = (state) => h('span', { class: 'fc-mark', dataset: { state } }, icon(STATE[state].icon), h('span', null, STATE[state].label));

/** The section for the page of accounts; null while the server does not say. */
export function agentsCompared(comparison) {
  const { agents, differ, same } = compare(comparison);
  if (!agents.length) return null;
  const sec = section('What each agent can do', { id: 'agents-compared' });
  // Gaps of several agents for the same reason are told once.
  const told = (gaps) => {
    const by = new Map();
    for (const g of gaps) {
      const key = `${g.reason}|${g.why}|${g.instead}`;
      if (!by.has(key)) by.set(key, { ...g, who: [] });
      by.get(key).who.push(agentShort(g.agent));
    }
    return [...by.values()];
  };
  sec.append(
    h('p', { class: 'small muted' }, `Where something is missing, the reason is the agent's CLI, its provider's terms, or that nobody has built it yet. Checked on ${comparison.checked_at} with ${comparison.checked_with}.`),
    h('div', { class: 'card fc' }, h('table', { class: 'fc-table' },
      h('thead', null, h('tr', null, h('th', { scope: 'col' }, 'Feature'), agents.map((a) => h('th', { scope: 'col' }, avatar(a, { small: true }), h('span', null, agentShort(a)))))),
      differ.map((f) => h('tbody', null,
        h('tr', null, h('th', { scope: 'row' }, f.name), agents.map((a) => h('td', null, mark(f.agents[a]?.state || 'yes')))),
        h('tr', { class: 'fc-why' }, h('td', { colspan: String(agents.length + 1) }, told(f.gaps).map((g) => h('p', null,
          h('b', null, g.who.join(', ')), ' ', tag(REASON[g.reason]?.label || g.reason, { title: REASON[g.reason]?.title }), ' ', g.why, g.instead ? [' ', h('span', { class: 'fc-instead' }, g.instead)] : null)))))),
      h('tbody', null, h('tr', { class: 'fc-why' }, h('td', { colspan: String(agents.length + 1) }, h('p', null, h('b', null, 'All of them: ')), h('ul', null, same.map((n) => h('li', null, n)))))))));
  return sec;
}
