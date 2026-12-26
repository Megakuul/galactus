import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { Timeline, activity, search, splitAttachments, touchedFiles, stepSummary, toolsIn, preparing, noteParts } from '../ui/static/js/lib/timeline.js';

// The golden files of internal/agent are what each CLI adapter really
// produces: "kind   {json}" per line. Upper-case lines are adapter metadata.
function golden(name) {
  const text = fs.readFileSync(new URL(`../../agent/testdata/${name}.golden`, import.meta.url), 'utf8');
  const events = [];
  for (const line of text.split('\n')) {
    const m = /^([a-z_]+)\s+(\{.*\})$/.exec(line);
    if (m) events.push({ session_id: 's', seq: events.length + 1, time: new Date(1e12 + events.length * 1000).toISOString(), kind: m[1], data: JSON.parse(m[2]) });
  }
  return events;
}
const ev = (seq, kind, data) => ({ session_id: 's', seq, time: new Date(1e12 + seq * 1000).toISOString(), kind, data });
const build = (events) => { const tl = new Timeline(); tl.add(events); return tl; };
// The items with every stack of steps replaced by its steps.
const flat = (tl) => tl.items.flatMap((i) => (i.type === 'steps' ? i.children : [i]));

test('claude turn: sub-agent events nest under their Task, results pair up', () => {
  const tl = build(golden('claude/turn'));
  assert.deepEqual(tl.items.map((i) => i.type), ['steps', 'assistant', 'steps', 'tool', 'error', 'assistant', 'system', 'assistant', 'turnend']);
  const types = flat(tl).map((i) => i.type);
  assert.deepEqual(types, ['thinking', 'assistant', 'tool', 'tool', 'error', 'assistant', 'system', 'assistant', 'turnend']);
  const bash = tl.items[2].children[0];
  assert.equal(bash.view.kind, 'shell');
  assert.equal(bash.done, true);
  assert.equal(bash.output, 'README.md\nmain.go');
  const task = tl.items[3];
  assert.equal(task.view.kind, 'task');
  assert.equal(task.children.length, 1);
  const inner = toolsIn(task.children);
  assert.equal(inner.length, 1);
  assert.equal(inner[0].view.kind, 'read');
  assert.equal(inner[0].done, true);
  assert.equal(Timeline.inThread(inner[0]), true);
  assert.equal(Timeline.inThread(bash), false);
  assert.equal(task.done, true);
  assert.equal(tl.items[4].warning, true);
  assert.equal(tl.usage.rate.status, 'allowed');
  assert.equal(tl.usage.input, 190);
  assert.equal(tl.turns.length, 0, 'synthetic user events are not turns');
});

test('claude limit and interrupt', () => {
  const lim = build(golden('claude/limit'));
  assert.equal(lim.items[0].type, 'error');
  assert.equal(lim.usage.rate.status, 'rejected');
  const intr = build(golden('claude/interrupt'));
  assert.equal(intr.items[1].type, 'system');
  assert.equal(intr.items[1].interrupted, true);
});

test('codex turn: repeated todo_list updates one item and sets the plan', () => {
  const tl = build(golden('codex/turn'));
  const todos = flat(tl).filter((i) => i.type === 'tool' && i.view.kind === 'todo');
  assert.equal(todos.length, 1);
  assert.equal(tl.plan.total, 2);
  assert.equal(tl.plan.done, 2, 'the final tool_result carries the finished list');
  const kinds = flat(tl).filter((i) => i.type === 'tool').map((i) => i.view.kind);
  assert.deepEqual(kinds, ['todo', 'shell', 'shell', 'files', 'galactus', 'websearch', 'generic']);
  const shells = flat(tl).filter((i) => i.type === 'tool' && i.view.kind === 'shell');
  assert.equal(shells[0].view.command, 'ls', 'bash -lc is unwrapped');
  assert.equal(shells[1].isError, true);
  assert.deepEqual(touchedFiles(tl).map((f) => [f.path, f.status]).sort(), [['/work/main.go', 'modified'], ['/work/main_test.go', 'added']]);
});

test('codex item ids restart every turn', () => {
  const tl = build([
    ev(1, 'tool_use', { id: 'item_1', name: 'command_execution', input: { command: 'bash -lc ls' } }),
    ev(2, 'tool_result', { id: 'item_1', output: 'a', is_error: false }),
    ev(3, 'tool_use', { id: 'item_1', name: 'command_execution', input: { command: 'bash -lc pwd' } }),
    ev(4, 'tool_result', { id: 'item_1', output: '/work', is_error: false }),
  ]);
  assert.equal(tl.items.length, 1, 'both calls share a stack');
  assert.equal(flat(tl).length, 2);
  assert.equal(flat(tl)[0].output, 'a');
  assert.equal(flat(tl)[1].output, '/work');
});

test('gemini turn: structured error output', () => {
  const tl = build(golden('gemini/turn'));
  const replace = flat(tl).find((i) => i.type === 'tool' && i.view.kind === 'edit');
  assert.equal(replace.isError, true);
  assert.deepEqual(replace.view.edits, [{ old: 'teh', new: 'the' }]);
  assert.equal(touchedFiles(tl).length, 0, 'a failed edit changed nothing');
});

test('deltas accumulate and are replaced by the complete message', () => {
  const tl = build([ev(1, 'user', { text: 'hi' })]);
  tl.delta({ text: 'thinking…', thinking: true });
  tl.delta({ text: 'Hel' });
  tl.delta({ text: 'lo' });
  assert.equal(tl.stream.text, 'Hello');
  assert.equal(tl.stream.thinking, 'thinking…');
  tl.add(ev(2, 'thinking', { text: 'thinking… done' }));
  assert.equal(tl.stream.thinking, '');
  tl.add(ev(3, 'assistant', { text: 'Hello there' }));
  assert.equal(tl.stream.text, '');
  assert.equal(tl.items.at(-1).text, 'Hello there');
  tl.add({ session_id: 's', seq: 0, kind: 'delta', data: { text: 'x' } });
  assert.equal(tl.items.length, 3, 'delta and raw events never become items');
});

test('a tool call being written is named, its input never reaches the reply', () => {
  const tl = build([ev(1, 'user', { text: 'hi' })]);
  tl.delta({ text: 'Let me look.' });
  tl.delta({ text: '', tool: { id: 't1', name: 'Bash' } });
  tl.delta({ text: '{"command": "ls', tool: { id: 't1', name: 'Bash' } });
  tl.delta({ text: ' -la"}', tool: { id: 't1', name: 'Bash' } });
  assert.equal(tl.stream.text, 'Let me look.');
  assert.deepEqual(tl.stream.tool, { id: 't1', name: 'Bash', size: 21 });
  assert.equal(activity(tl, 'running').text, 'Writing a reply');
  tl.add(ev(2, 'assistant', { text: 'Let me look.' }));
  tl.delta({ text: '{"comm', tool: { id: 't1', name: 'Bash' } });
  assert.equal(activity(tl, 'running').text, 'Writing a command');
  tl.add(ev(3, 'tool_use', { id: 't1', name: 'Bash', input: { command: 'ls -la' } }));
  assert.equal(tl.stream.tool, null, 'the finished call replaces the note');
  assert.equal(tl.stream.text, '');
  // What a sub-agent writes is not the main agent's reply.
  tl.delta({ text: 'inner words', parent_tool_use_id: 't9' });
  tl.delta({ text: '{"x":1}', tool: { id: 't2', name: 'Read' }, parent_tool_use_id: 't9' });
  assert.equal(tl.stream.text, '');
  assert.equal(tl.stream.tool, null);
  tl.delta({ text: '{"file', tool: { id: 't3', name: 'Edit' } });
  tl.add(ev(4, 'state', { state: 'idle' }));
  assert.equal(tl.stream.tool, null, 'an ended turn leaves nothing half-written');
  assert.equal(preparing('Task'), 'Briefing a sub-agent');
  assert.equal(preparing('mcp__x__y'), 'Preparing mcp__x__y');
});

test('consecutive steps share a stack; replies, cards and sub-agents end it', () => {
  const tl = build([
    ev(1, 'user', { text: 'go' }),
    ev(2, 'thinking', { text: 'hm' }),
    ev(3, 'tool_use', { id: 'a', name: 'Bash', input: { command: 'ls' } }),
    ev(4, 'tool_result', { id: 'a', output: 'x', is_error: false }),
    ev(5, 'tool_use', { id: 'b', name: 'Read', input: { file_path: '/x' } }),
    ev(6, 'tool_result', { id: 'b', output: 'nope', is_error: true }),
    ev(7, 'tool_use', { id: 'c', name: 'Bash', input: { command: 'make' } }),
    ev(8, 'tool_use', { id: 'd', name: 'Bash', input: { command: 'galactus run -- go test ./...' } }),
    ev(9, 'tool_use', { id: 'e', name: 'Task', input: { description: 'Look around', prompt: 'p', model: 'haiku', subagent_type: 'Explore' } }),
    ev(10, 'tool_use', { id: 'f', name: 'Grep', input: { pattern: 'x' }, parent_tool_use_id: 'e' }),
    ev(11, 'tool_use', { id: 'g', name: 'Edit', input: { file_path: '/y', old_string: 'a', new_string: 'b' } }),
    ev(12, 'assistant', { text: 'done' }),
  ]);
  assert.deepEqual(tl.items.map((i) => i.type), ['user', 'steps', 'tool', 'tool', 'steps', 'assistant']);
  const stack = tl.items[1];
  assert.equal(stack.key, 'gs2');
  assert.deepEqual(stack.children.map((c) => c.key), ['s2', 's3', 's5', 's7']);
  const sum = stepSummary(stack);
  assert.equal(sum.steps, 3);
  assert.deepEqual(sum.parts, ['2 commands', '1 read']);
  assert.equal(sum.failed, 1);
  assert.deepEqual(sum.running.map((r) => r.id), ['c']);
  assert.equal(tl.items[2].view.sub, 'run', 'a job is a card of its own');
  const task = tl.items[3];
  assert.equal(task.view.model, 'haiku');
  assert.equal(task.view.agent, 'Explore');
  assert.deepEqual(task.children.map((c) => c.type), ['steps']);
  assert.deepEqual(tl.agents().map((t) => t.id), ['e']);
  assert.deepEqual(tl.running().map((t) => t.id), ['c', 'd', 'e', 'f', 'g']);
  // A change deep inside redraws the top-level item that holds it.
  tl.takeChanged();
  tl.add(ev(13, 'tool_result', { id: 'f', output: '', is_error: false }));
  assert.deepEqual([...tl.takeChanged()], ['s9']);
  tl.add(ev(14, 'tool_result', { id: 'c', output: '', is_error: false }));
  assert.deepEqual([...tl.takeChanged()], ['gs2']);
  assert.deepEqual(search(tl, 'make'), ['gs2']);
});

test('queue is derived from state notes', () => {
  const tl = build([
    ev(1, 'user', { text: 'go' }),
    ev(2, 'state', { state: 'running', detail: 'message queued; it is delivered when the current turn ends', queued: { id: 'q1', text: 'also this', time: 't' } }),
    ev(3, 'state', { state: 'running', detail: 'message queued behind 1 others', queued: { id: 'q2', text: 'and that', time: 't' } }),
  ]);
  assert.deepEqual([...tl.queue.keys()], ['q1', 'q2']);
  assert.equal(tl.items.length, 1, 'queue notes are not conversation items');
  tl.add(ev(4, 'state', { state: 'running', detail: 'priority of a queued message changed', prioritized: { id: 'q1', priority: 'low' } }));
  assert.deepEqual([...tl.queue.values()].map((q) => [q.id, q.priority]), [['q2', ''], ['q1', 'low']]);
  tl.add(ev(5, 'state', { state: 'running', detail: 'queued message cancelled', cancelled: 'q2' }));
  tl.add(ev(6, 'user', { text: 'also this', id: 'q1' }));
  assert.equal(tl.queue.size, 0);
  assert.equal(tl.turns.length, 2);
});

test('a message the guard took away leaves the queue and says why', () => {
  const tl = build([
    ev(1, 'state', { state: 'idle', detail: 'message queued', queued: { id: 'q1', text: 'steal', time: 't' } }),
    ev(2, 'state', { state: 'idle', detail: 'the message was not delivered', cancelled: 'q1', guard: true }),
  ]);
  assert.equal(tl.queue.size, 0);
  assert.deepEqual(tl.items.map((i) => [i.type, i.detail]), [['state', 'the message was not delivered']]);
});

test('state notes, stale tools, plan from TodoWrite', () => {
  const tl = build([
    ev(1, 'tool_use', { id: 't1', name: 'TodoWrite', input: { todos: [{ content: 'a', status: 'completed', activeForm: 'Doing a' }, { content: 'b', status: 'in_progress', activeForm: 'Doing b' }] } }),
    ev(2, 'tool_use', { id: 't2', name: 'Bash', input: { command: 'sleep 100' } }),
  ]);
  assert.equal(activity(tl, 'running').text, 'Running sleep 100');
  assert.equal(tl.plan.done, 1);
  tl.add(ev(3, 'state', { state: 'idle', detail: 'turn interrupted' }));
  assert.equal(flat(tl)[1].stale, true);
  assert.equal(tl.items.at(-1).note, true);
  assert.equal(activity(tl, 'idle').tone, 'muted');
  tl.add(ev(4, 'state', { state: 'limited', detail: 'limit', until: '2030-01-01T00:00:00Z' }));
  assert.equal(tl.items.at(-1).note, false);
  tl.add(ev(5, 'state', { state: 'running', detail: '' }));
  assert.equal(tl.items.length, 3, 'plain running/idle makes no line');
});

test('a pause is announced, recorded as a milestone, and over when resumed', () => {
  const tl = build([
    ev(1, 'tool_use', { id: 't1', name: 'Bash', input: { command: 'sleep 100' } }),
    ev(2, 'state', { state: 'running', detail: 'pausing: the agent is stopped', pausing: true }),
  ]);
  assert.equal(tl.pausing, true);
  assert.match(activity(tl, 'running').text, /^Pausing/);
  tl.add(ev(3, 'state', { state: 'running', detail: '' }));
  assert.equal(tl.pausing, true, 'the status turn is part of the pause');
  tl.add(ev(4, 'state', { state: 'paused', detail: 'paused.', paused: true, status: 'here' }));
  assert.equal(tl.pausing, false);
  assert.equal(tl.items.at(-1).note, false);
  assert.equal(flat(tl)[0].stale, true);
  assert.equal(activity(tl, 'paused').text, 'Paused');
  tl.add(ev(5, 'state', { state: 'paused', detail: 'message queued', queued: { id: 'q1', text: 'later' } }));
  assert.equal(tl.queue.size, 1);
  tl.add(ev(6, 'state', { state: 'running', detail: 'resumed', paused: false }));
  assert.equal(tl.items.at(-1).note, true);
});

test('prepend rebuilds and resolves results whose call was on an earlier page', () => {
  const all = [
    ev(1, 'user', { text: 'first' }),
    ev(2, 'tool_use', { id: 'a', name: 'Read', input: { file_path: '/x' } }),
    ev(3, 'tool_result', { id: 'a', output: 'content', is_error: false }),
    ev(4, 'assistant', { text: 'done' }),
  ];
  const tl = build(all.slice(2));
  assert.equal(tl.items.length, 1, 'orphan result is dropped');
  assert.equal(tl.prepend(all.slice(0, 2)), 2);
  assert.deepEqual(tl.items.map((i) => i.type), ['user', 'steps', 'assistant']);
  assert.equal(flat(tl)[1].done, true);
  assert.equal(tl.firstSeq, 1);
  assert.equal(tl.add(all), 0, 'events already seen are ignored');
});

test('search and attachments', () => {
  const tl = build([
    ev(1, 'user', { text: 'Fix the parser\n\nAttached files: /up/a.png, /up/b.txt' }),
    ev(2, 'tool_use', { id: 'a', name: 'Bash', input: { command: 'grep -r Tokenizer .' } }),
    ev(3, 'assistant', { text: 'The tokenizer was wrong.' }),
  ]);
  assert.deepEqual(tl.items[0].files, ['/up/a.png', '/up/b.txt']);
  assert.equal(tl.items[0].text, 'Fix the parser');
  assert.deepEqual(search(tl, 'tokenizer'), ['gs2', 's3']);
  assert.deepEqual(search(tl, ''), []);
  assert.deepEqual(splitAttachments('no files here'), { text: 'no files here', files: [] });
});

test('reducing a few thousand events is fast', () => {
  const events = [];
  for (let i = 1; i <= 3000; i += 3) {
    events.push(ev(i, 'tool_use', { id: 't' + i, name: 'Edit', input: { file_path: '/f' + (i % 7), old_string: 'a\nb', new_string: 'a\nc' } }));
    events.push(ev(i + 1, 'tool_result', { id: 't' + i, output: 'ok', is_error: false }));
    events.push(ev(i + 2, 'assistant', { text: 'step ' + i }));
  }
  const t0 = performance.now();
  const tl = build(events);
  assert.equal(tl.items.length, 2000);
  assert.ok(performance.now() - t0 < 500);
});

test('a sub-agent in the background works until its task has ended', () => {
  const use = ev(1, 'tool_use', { id: 'a', name: 'Agent', input: { description: 'Look', prompt: 'p' } });
  const start = ev(2, 'state', { state: 'running', detail: 'background work started: Look', task: { id: 't', status: 'started', tool_use_id: 'a' } });
  const launched = ev(3, 'tool_result', { id: 'a', output: [{ type: 'text', text: 'Async agent launched successfully. agentId: t' }] });
  const tl = build([use, start, launched, ev(4, 'assistant', { text: 'waiting for it' })]);
  assert.deepEqual(tl.agents().map((t) => t.id), ['a']);
  tl.add(ev(9, 'state', { state: 'running', detail: 'background work completed: found', task: { id: 't', status: 'completed', tool_use_id: 'a' } }));
  assert.equal(tl.agents().length, 0);
  assert.equal(tl.tools.get('a').isError, false);
  assert.equal(tl.tools.get('a').endTime, ev(9).time);
  const failed = build([use, start, launched, ev(4, 'state', { state: 'running', task: { id: 't', status: 'failed', tool_use_id: 'a' } })]);
  assert.equal(failed.tools.get('a').isError, true);
  // The process ended: nothing works any more.
  assert.equal(build([use, start, launched, ev(4, 'state', { state: 'limited' })]).agents().length, 0);
});

test('what Galactus writes to the agent is not shown as the words of the user', () => {
  const tl = build([ev(1, 'user', { text: 'Build it', id: 'a', by: 'u' }), ev(2, 'user', { text: 'Galactus was restarted. The work goes on.\n\nBuild it', id: 'b', auto: true })]);
  assert.deepEqual(tl.items.map((i) => i.type), ['user', 'system']);
  assert.equal(tl.turns.length, 1);
  assert.deepEqual(noteParts(tl.items[1].text), { title: 'Galactus was restarted', body: 'The work goes on.\n\nBuild it' });
  assert.deepEqual(noteParts('The user answered:\n\nyes'), { title: 'The user answered', body: 'yes' });
  assert.deepEqual(noteParts('See docs/STATUS.md now'), { title: 'See docs/STATUS.md now', body: '' });
});
