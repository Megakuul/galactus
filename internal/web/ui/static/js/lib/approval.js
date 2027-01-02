// What a request to the owner of a project (core.Approval) says. Pure.

const HOW = { start: 'started the session', message: 'wrote', answer: 'answered a question', terminal: 'used the terminal', file: 'added a file', ship: 'had it delivered' };

/** Everybody once, in the order they came. */
const names = (a) => [...new Set((a.asked || []).map((x) => x.name))];

/** "Mira asks to deliver this in", before the name of the project. */
export function approvalTitle(a) {
  const who = names(a);
  const people = who.length > 2 ? `${who[0]} and ${who.length - 1} others` : who.join(' and ') || 'Somebody';
  const one = who.length < 2;
  const what = { deploy: `deploy this to ${a.target} from`, rollback: `go back to an earlier version in ${a.target} of` }[a.action] || `deliver this in`;
  return `${people} ${one ? 'asks' : 'ask'} to ${what}`;
}

/** What they said and did: {name, how, text, at}. A deed is left out when words of the same person say more. */
export function approvalWords(a) {
  const all = a.asked || [];
  return all.filter((x) => x.text || !all.some((o) => o.text && o.user_id === x.user_id && (x.how === 'start' || x.how === 'message')))
    .map((x) => ({ name: x.name, how: HOW[x.how] || 'had a part in it', text: x.text || '', at: x.at || '' }));
}
