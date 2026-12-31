// What each agent can do, as /meta tells it (core.AgentComparison).

const YES = { state: 'yes' };

/** How far an agent has a feature: {state, reason?, why?, instead?}. A server that does not say is taken to have it. */
export function support(comparison, agent, id) {
  const f = (comparison?.features || []).find((x) => x.id === id);
  return f?.agents?.[agent] || YES;
}

/** The whole reason as a sentence or two; '' where nothing is missing. */
export const gapText = (s) => (s.state === 'yes' ? '' : [s.why, s.instead].filter(Boolean).join(' '));

export const REASON = {
  cli: { label: 'CLI', title: 'Its CLI cannot do it' },
  terms: { label: 'Provider', title: 'Its provider does not allow or support it' },
  open: { label: 'Not built yet', title: 'Nothing stands in the way but the work' },
  choice: { label: 'Left out', title: 'Galactus leaves it out by choice' },
};
export const STATE = {
  yes: { label: 'Yes', icon: 'check', tone: 'ok' },
  partly: { label: 'Partly', icon: 'circle-check', tone: 'warning' },
  no: { label: 'No', icon: 'x', tone: 'muted' },
};

/** The features some agent lacks, with the agents' gaps, and the names of those all have. */
export function compare(comparison) {
  const agents = comparison?.agents || [];
  const differ = [];
  const same = [];
  for (const f of comparison?.features || []) {
    const gaps = agents.map((a) => ({ agent: a, ...support(comparison, a, f.id) })).filter((g) => g.state !== 'yes');
    if (gaps.length) differ.push({ ...f, gaps });
    else same.push(f.name);
  }
  return { agents, differ, same };
}
