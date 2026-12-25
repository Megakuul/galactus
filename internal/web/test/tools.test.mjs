import { test } from 'node:test';
import assert from 'node:assert/strict';
import { describe, outputText, todoItems, exitCode, parseRunOutput, shortPath } from '../ui/static/js/lib/tools.js';
import { tokenize, words, commands, unwrap, findGalactus, quote } from '../ui/static/js/lib/shell.js';

test('shell words, quotes and operators', () => {
  assert.deepEqual(words(`echo "a b" 'c d' e\\ f`), ['echo', 'a b', 'c d', 'e f']);
  assert.deepEqual(commands('cd x && make test | tee log; echo done > out.txt'), [['cd', 'x'], ['make', 'test'], ['tee', 'log'], ['echo', 'done']]);
  assert.equal(tokenize('a # comment\nb').filter((t) => t.word).length, 2);
  assert.equal(quote('a b'), "'a b'");
});

test('unwrap bash -lc', () => {
  assert.equal(unwrap("bash -lc 'go test ./...'"), 'go test ./...');
  assert.equal(unwrap(['bash', '-lc', 'ls -la']), 'ls -la');
  assert.equal(unwrap('ls && bash -lc x'), 'ls && bash -lc x');
  assert.equal(unwrap(['go', 'test', './...']), 'go test ./...');
});

test('galactus commands are recognised', () => {
  const run = findGalactus('cd app && galactus run --os linux --gpu --min-vram 16G -e CI=1 -- go test ./...');
  assert.equal(run.sub, 'run');
  assert.deepEqual(run.command, ['go', 'test', './...']);
  assert.equal(run.flags.os, 'linux');
  assert.equal(run.flags.gpu, true);
  const det = findGalactus('JOB=$(galactus run --detach -- npm run dev) && echo $JOB');
  assert.equal(det.assign, 'JOB');
  assert.deepEqual(det.command, ['npm', 'run', 'dev']);
  const ask = describe('Bash', { command: 'galactus ask --option "Postgres" --option SQLite "Which database?"' });
  assert.equal(ask.kind, 'galactus');
  assert.equal(ask.sub, 'ask');
  assert.equal(ask.question, 'Which database?');
  assert.deepEqual(ask.options, ['Postgres', 'SQLite']);
  const noted = describe('Bash', { command: 'galactus ask --recommend SQLite --details "Why." --option "SQLite | nothing to run" --option Postgres "Which database?"' });
  assert.equal(noted.question, 'Which database?');
  assert.deepEqual(noted.options, ['SQLite', 'Postgres']);
  assert.equal(describe('command_execution', { command: "bash -lc 'galactus preview --port 5173 --job j1'" }).port, 5173);
  assert.equal(describe('Bash', { command: 'galactus deploy staging' }).cluster, 'staging');
  assert.equal(describe('Bash', { command: 'galactus pr --title "Add x" --body "y"' }).prTitle, 'Add x');
  // ship is the same card as its older name pr.
  const ship = describe('Bash', { command: 'galactus ship --title "Add y"' });
  assert.equal(ship.sub, 'pr');
  assert.equal(ship.prTitle, 'Add y');
  assert.equal(describe('Bash', { command: 'galactus ship' }).title, 'Ship');
  assert.equal(describe('Bash', { command: 'galactus artifact dist/app.tar.gz' }).title, 'app.tar.gz');
  assert.equal(describe('galactus.nodes', {}).sub, 'nodes');
  assert.equal(findGalactus('echo galactus run'), null);
  assert.equal(describe('Bash', { command: 'ls -la' }).kind, 'shell');
});

test('every CLI maps to the same kinds', () => {
  const kinds = (pairs) => pairs.map(([n, i]) => describe(n, i).kind);
  assert.deepEqual(kinds([['Bash', { command: 'ls' }], ['run_shell_command', { command: 'ls' }], ['command_execution', { command: 'ls' }]]), ['shell', 'shell', 'shell']);
  assert.deepEqual(kinds([['Read', {}], ['read_file', {}], ['Edit', {}], ['replace', {}], ['MultiEdit', {}], ['Write', {}], ['write_file', {}]]), ['read', 'read', 'edit', 'edit', 'edit', 'write', 'write']);
  assert.deepEqual(kinds([['Grep', {}], ['Glob', {}], ['WebFetch', {}], ['WebSearch', {}], ['google_web_search', {}], ['web_search', {}]]), ['search', 'search', 'fetch', 'websearch', 'websearch', 'websearch']);
  assert.deepEqual(kinds([['TodoWrite', {}], ['todo_list', {}], ['write_todos', {}], ['Task', {}], ['file_change', {}], ['mcp__linear__create_issue', {}], ['Whatever', {}]]), ['todo', 'todo', 'todo', 'task', 'files', 'mcp', 'generic']);
  const multi = describe('MultiEdit', { file_path: '/a/b/c/d.go', edits: [{ old_string: 'x', new_string: 'y' }, { old_string: 'p', new_string: 'q' }] });
  assert.equal(multi.edits.length, 2);
  assert.equal(multi.title, '…/b/c/d.go');
  assert.equal(describe('Read', { file_path: '/x.go', offset: 40, limit: 14 }).range, 'lines 40–53');
  assert.equal(describe('mcp__linear__create_issue', {}).server, 'linear');
});

test('todo items from each CLI', () => {
  assert.deepEqual(todoItems({ todos: [{ content: 'a', status: 'in_progress', activeForm: 'Doing a' }] }), [{ text: 'a', status: 'in_progress', active: 'Doing a' }]);
  assert.deepEqual(todoItems({ items: [{ text: 'a', completed: true }, { text: 'b', completed: false }] }).map((t) => t.status), ['completed', 'pending']);
  assert.deepEqual(todoItems({ todos: [{ description: 'a', status: 'done' }] })[0].status, 'completed');
  assert.deepEqual(todoItems(null), []);
});

test('output text of every result shape', () => {
  assert.equal(outputText('plain'), 'plain');
  assert.equal(outputText([{ type: 'text', text: 'a' }, { type: 'text', text: 'b' }]), 'a\nb');
  assert.equal(outputText({ content: [{ type: 'text', text: '[]' }], structured_content: null }), '[]');
  assert.equal(outputText({ type: 'TOOL_EXECUTION_ERROR', message: 'old_string not found' }), 'old_string not found');
  assert.equal(outputText(null), '');
  assert.match(outputText({ a: 1, b: { c: 2 }, d: 3, e: 4 }), /"a": 1/);
});

test('exit codes and galactus run progress', () => {
  assert.equal(exitCode('Exit code 2\nboom'), 2);
  assert.equal(exitCode('fine'), null);
  const p = parseRunOutput('galactus: syncing working tree to atlas\ngalactus: running on atlas\nFAIL pkg\ngalactus: exit code 1 on atlas after 41.2s');
  assert.deepEqual([p.node, p.exit, p.took, p.output], ['atlas', 1, '41.2s', 'FAIL pkg']);
  assert.equal(parseRunOutput('galactus: exit code 0 on io-win (took 3s)').took, '3s');
  assert.equal(parseRunOutput('j1\ngalactus: job j1 keeps running on atlas; output: galactus logs j1 -f').jobID, 'j1');
  assert.equal(shortPath('/a/b/c/d'), '…/c/d');
});

test('data is told from text, and named in words', async () => {
  const { structured, fieldLabel, gist, plainError, describe } = await import('../ui/static/js/lib/tools.js');
  assert.deepEqual(structured('{"a":1}'), { a: 1 });
  assert.deepEqual(structured(' [1,2] '), [1, 2]);
  assert.equal(structured('plain {text}'), null);
  assert.equal(structured('{broken'), null);
  assert.equal(structured('42'), null);
  assert.equal(structured([{ type: 'text', text: 'hello' }]), null, 'text blocks are text');
  assert.deepEqual(structured([{ type: 'text', text: '{"ok":true}' }]), { ok: true }, 'unless the text is data');
  assert.deepEqual(structured({ content: [{ type: 'text', text: '{"n":2}' }], isError: false }), { n: 2 });
  assert.deepEqual(structured({ content: [{ type: 'text', text: 'done' }] }), null);
  assert.equal(fieldLabel('max_memory_bytes'), 'Max memory bytes');
  assert.equal(fieldLabel('subagentType'), 'Subagent type');
  assert.equal(fieldLabel('node_id'), 'Node ID');
  assert.equal(fieldLabel('url'), 'URL');
  assert.equal(gist({ limit: 3, query: 'open issues' }), 'open issues');
  assert.equal(gist({ n: 1 }), '');
  assert.equal(plainError('API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}'), 'API Error: 529: Overloaded');
  assert.equal(plainError('{"error":"not found"}'), 'not found');
  assert.equal(plainError('exit status 1'), 'exit status 1');
  assert.equal(plainError('odd {braces} here'), 'odd {braces} here');
  assert.equal(describe('mcp__github__list_issues', { query: 'bug' }).title, 'List issues: bug');
  assert.equal(describe('SomeTool', { description: 'Do the thing' }).title, 'Do the thing');
  assert.equal(describe('SomeTool', { description: 'Do the thing' }).verb, 'Some tool');
});
