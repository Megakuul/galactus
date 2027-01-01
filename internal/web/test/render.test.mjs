import { test } from 'node:test';
import assert from 'node:assert/strict';
import { parseAnsi, stripAnsi, color256, hasAnsi } from '../ui/static/js/lib/ansi.js';
import { diffAll, diffTexts, toHunks, parseUnified, inlineChange, markInline } from '../ui/static/js/lib/diff.js';
import { highlight, highlightLines, normalizeLang, langFromPath } from '../ui/static/js/lib/highlight.js';
import { fuzzy, rank } from '../ui/static/js/lib/fuzzy.js';
import { buildOverview, needsOf, digestSummary } from '../ui/static/js/lib/overview.js';
import { fmtCountdown, fmtCount, stateTone, throttle } from '../ui/static/js/lib/format.js';

test('ansi: colours, attributes, reset', () => {
  const [line] = parseAnsi('\x1b[1;31mFAIL\x1b[0m ok \x1b[38;5;208morange\x1b[39m \x1b[38;2;1;2;3mrgb');
  assert.deepEqual(line.map((s) => [s.text, s.fg, s.bold]), [['FAIL', 1, true], [' ok ', null, false], ['orange', '#ff8700', false], [' ', null, false], ['rgb', '#010203', false]]);
  assert.equal(parseAnsi('\x1b[92mx')[0][0].fg, 10);
  assert.equal(color256(232), '#080808');
});

test('ansi: carriage returns, other sequences, lines', () => {
  assert.equal(stripAnsi('10%\r50%\r100%\ndone\n'), '100%\ndone');
  assert.equal(stripAnsi('a\x1b[2Kb\x1b]0;title\x07c\x1b[?25l'), 'bc');
  assert.equal(stripAnsi('a\r\nb'), 'a\nb');
  assert.equal(parseAnsi('').length, 1);
  assert.equal(hasAnsi('plain'), false);
  assert.equal(hasAnsi('\x1b[0m'), true);
});

test('diff of two texts', () => {
  const d = diffTexts('a\nb\nc\nd\ne\nf\ng\nh', 'a\nb\nc\nX\ne\nf\ng\nh\ni', 1);
  assert.deepEqual([d.additions, d.deletions], [2, 1]);
  assert.equal(d.hunks.length, 2);
  assert.equal(d.hunks[0].header, '@@ -3,3 +3,3 @@');
  assert.deepEqual(d.hunks[0].lines.map((l) => l.type), ['ctx', 'del', 'add', 'ctx']);
  assert.equal(diffAll('', 'x\ny').every((l) => l.type === 'add'), true);
  assert.equal(diffAll('x', 'x')[0].type, 'ctx');
  assert.equal(toHunks(diffAll('same', 'same')).length, 0);
  const big = Array.from({ length: 3000 }, (_, i) => 'l' + i);
  assert.equal(diffTexts(big.join('\n'), big.slice().reverse().join('\n')).hunks.length > 0, true);
});

test('unified diff parsing', () => {
  const files = parseUnified(`diff --git a/x.go b/x.go
index 1..2 100644
--- a/x.go
+++ b/x.go
@@ -1,3 +1,4 @@ func main() {
 a
-b
+B
+c
 d
diff --git a/new.txt b/new.txt
new file mode 100644
--- /dev/null
+++ b/new.txt
@@ -0,0 +1 @@
+hello
\\ No newline at end of file
diff --git a/img.png b/img.png
Binary files a/img.png and b/img.png differ
`);
  assert.equal(files.length, 3);
  assert.deepEqual([files[0].path, files[0].additions, files[0].deletions, files[0].hunks[0].section], ['x.go', 2, 1, 'func main() {']);
  assert.deepEqual(files[0].hunks[0].lines.map((l) => [l.oldNo, l.newNo]), [[1, 1], [2, null], [null, 2], [null, 3], [3, 4]]);
  assert.equal(files[1].status, 'added');
  assert.equal(files[2].binary, true);
  assert.deepEqual(parseUnified(''), []);
});

test('inline change marks', () => {
  assert.deepEqual(inlineChange('const a = 1;', 'const a = 2;'), [10, 11, 11]);
  assert.equal(inlineChange('abc', 'xyz'), null);
  const lines = markInline([{ type: 'del', text: 'foo(1)' }, { type: 'add', text: 'foo(2)' }]);
  assert.deepEqual(lines[0].mark, [4, 5]);
});

test('highlighting', () => {
  const types = (code, lang) => highlight(code, lang).filter((t) => t.t).map((t) => `${t.t}:${t.v}`);
  assert.deepEqual(types('func main() { return "x" // c\n}', 'go'), ['kw:func', 'fn:main', 'kw:return', 'str:"x"', 'com:// c']);
  assert.deepEqual(types('{"a": 1, "b": "c"}', 'json'), ['prop:"a"', 'op::', 'num:1', 'prop:"b"', 'op::', 'str:"c"']);
  assert.ok(types('const re = /a\\/b/g; x = 4 / 2', 'js').includes('str:/a\\/b/g'));
  assert.ok(types('# c\nif true; then echo "$HOME"; fi', 'bash').includes('kw:then'));
  assert.deepEqual(types('+a\n-b\n@@ x', 'diff'), ['add:+a', 'del:-b', 'meta:@@ x']);
  assert.ok(types('<a href="x">t</a>', 'html').includes('attr:href'));
  assert.equal(highlight('a <b> c', 'nope').length, 1);
  assert.equal(highlight('x'.repeat(70000), 'go').length, 1);
  assert.equal(highlight('s = """a\nb"""', 'python').map((t) => t.v).join(''), 's = """a\nb"""');
  assert.equal(highlightLines('a\n\nb', 'go').length, 3);
  assert.deepEqual([normalizeLang('TypeScript'), normalizeLang('sh'), langFromPath('/a/b.rs'), langFromPath('flake.nix'), langFromPath('Makefile'), langFromPath('x')], ['js', 'sh', 'rust', 'nix', 'sh', '']);
  for (const lang of ['go', 'js', 'py', 'rust', 'c', 'sh', 'json', 'yaml', 'toml', 'nix', 'css', 'sql', 'html', 'diff']) {
    const src = 'a = "b" # c\n{ x: 1; }\n\'q\' /* r */ <t y="z">';
    assert.equal(highlight(src, lang).map((t) => t.v).join(''), src, `${lang} keeps every character`);
  }
});

test('fuzzy ranking', () => {
  assert.ok(fuzzy('orb', 'Orbit Notes').score > fuzzy('orb', 'Reorbital').score);
  assert.equal(fuzzy('xyz', 'Orbit'), null);
  assert.deepEqual(fuzzy('on', 'Orbit Notes').ranges.length, 2);
  const r = rank('pt', [{ n: 'Pathtracer' }, { n: 'Galactus' }, { n: 'Passkey test' }], (x) => [x.n]);
  assert.deepEqual(r.map((x) => x.item.n).sort(), ['Passkey test', 'Pathtracer']);
  assert.equal(rank('', [1, 2, 3], () => ['x'], 2).length, 2);
});

test('overview: needs and digest', () => {
  const now = Date.parse('2026-12-21T12:00:00Z');
  const t = (min) => new Date(now - min * 60000).toISOString();
  const d = {
    projects: [{ id: 'p1', name: 'One' }],
    sessions: [
      { id: 's1', project_id: 'p1', state: 'idle', updated_at: t(5), created_at: t(600) },
      { id: 's2', project_id: 'p1', state: 'idle', updated_at: t(5), created_at: t(600) },
      { id: 's3', project_id: 'p1', state: 'failed', updated_at: t(50), created_at: t(55) },
      { id: 's4', project_id: 'p1', state: 'running', updated_at: t(1), created_at: t(600) },
      { id: 's5', project_id: 'p1', state: 'limited', updated_at: t(500), created_at: t(600), limited_until: t(-60) },
    ],
    questions: [{ id: 'q1', project_id: 'p1', session_id: 's4', text: '?', asked_at: t(2) }],
    accounts: [{ id: 'a', usage: { limited_until: t(-60) } }, { id: 'b', usage: { limited_until: '0001-01-01T00:00:00Z' } },
      { id: 'c', needs_login: true, usage: { limited_until: t(-60) } }, { id: 'd', needs_login: true, disabled: true }],
    pullRequests: [{ project_id: 'p1', session_id: 's1', pr: { url: 'u', number: 1 }, opened_at: t(30) }],
    deployments: [{ id: 'd1', project_id: 'p1', cluster_id: 't', state: 'failed', started_at: t(40), ended_at: t(39) }, { id: 'd0', project_id: 'p1', cluster_id: 't', state: 'live', started_at: t(4000), ended_at: t(3990) }],
    ideas: [{ id: 'i1', project_id: '', text: 'x', created_at: t(10), session_id: '' }],
    nodes: [{ id: 'n', online: true, load: { running_jobs: 2 } }, { id: 'm', online: false }],
    clusters: [{ id: 't', name: 'main', machines: [{ id: 'm1', name: 'one', gone: true, last_seen: t(26) }, { id: 'm2', gone: true }, { id: 'm3', reachable: true }],
      services: [{ name: 'db', project_id: 'p1', machine_id: 'm1', waiting: true }, { name: 'web', project_id: 'p1', machine_id: 'm2' }] }],
    trouble: [{ id: 'backup/state', kind: 'backup', since: t(45) }, { id: 'disk/main', kind: 'disk', severe: true, since: t(30) }],
  };
  const o = buildOverview(d, { since: now - 120 * 60000, now });
  // Nothing waits for the user in a finished turn, in a session that is tried
  // again or whose limit lifts, or in a server whose services move by themselves.
  const keys = (more, opts) => needsOf({ ...d, ...more }, { now, ...opts }).map((n) => n.key);
  const stands = (...ids) => ({ followUps: [{ session_id: 's3', state: 'scheduled' }, { session_id: 's1', state: 'off' }].filter((f) => !ids.includes(f.session_id)).concat(ids.map((id) => ({ session_id: id, state: 'off', reason: 'its account is disabled', needs_user: true }))) });
  assert.deepEqual(keys(stands()), ['q:q1', 'm:m1', 't:disk/main', 'a:c', 'd:d1', 't:backup/state']);
  assert.deepEqual(keys(stands('s3', 's5')), ['q:q1', 'm:m1', 't:disk/main', 'a:c', 'd:d1', 't:backup/state', 's:s3', 's:s5']);
  assert.equal(needsOf({ ...d, ...stands('s3') }, { now }).at(-1).reason, 'its account is disabled');
  // One at rest is listed only while something is left that it cannot do.
  const rest = { ...stands(), sessions: [{ id: 's8', state: 'idle', updated_at: t(1) }] };
  rest.followUps = [{ session_id: 's8', state: 'off', reason: 'its account is disabled' }];
  assert.ok(!keys(rest).includes('s:s8'));
  rest.followUps[0].needs_user = true;
  assert.equal(needsOf({ ...d, ...rest }, { now }).find((n) => n.key === 's:s8').kind, 'stuck');
  // Nobody can say how it stands: a failure is shown rather than hidden.
  assert.deepEqual(keys({ followUps: null }), ['q:q1', 'm:m1', 't:disk/main', 'a:c', 'd:d1', 't:backup/state', 's:s3']);
  // The agent that shipped what failed is at work on it, unless a secret is missing.
  const by = (state, error) => ({ ...stands(), questions: [], sessions: [{ id: 's9', state }], deliveries: [{ commit: 'c', session_id: 's9' }],
    deployments: [{ ...d.deployments[0], commit: 'c', automatic: true, error }] });
  assert.ok(!keys(by('running')).includes('d:d1'));
  assert.ok(keys(by('idle')).includes('d:d1'));
  assert.ok(keys(by('running', 'web needs KEY, which has no value in the cluster main yet.')).includes('d:d1'));
  // Who started it by hand is told, not whoever wrote the commit; whom an update brought it from otherwise.
  const whose = (more) => needsOf({ ...by('idle'), sessions: [{ id: 's9', state: 'idle', for: 'anna' }], deployments: [{ ...d.deployments[0], commit: 'c', ...more }] }, { now }).find((n) => n.key === 'd:d1').for;
  assert.deepEqual([whose({ automatic: true }), whose({ started_by: 'linus' }), whose({})], ['anna', 'linus', '']);
  assert.ok(!needsOf(d, { now, seen: { 'd:d1': t(39) } }).some((n) => n.kind === 'deploy-failed'), 'put aside');
  assert.ok(!needsOf(d, { now: now + 8 * 86400000 }).some((n) => n.kind === 'deploy-failed'), 'long ago');
  assert.equal(o.limits.length, 1);
  assert.deepEqual([o.stats.running, o.stats.nodesOnline, o.stats.nodesTotal, o.stats.jobs], [1, 1, 2, 2]);
  const g = o.digest.find((x) => x.projectID === 'p1');
  assert.equal(g.entries.some((e) => e.session && e.session.id === 's5'), false, 'older than the period');
  assert.match(digestSummary(g), /1 working now · 2 sessions finished a turn · 1 failed · 1 pull request · 1 deployment/);
  assert.equal(o.digest.some((x) => x.projectID === '' && x.counts.idea === 1), true);
});

test('format additions', async () => {
  const now = Date.parse('2026-12-21T12:00:00Z');
  assert.equal(fmtCountdown('2026-12-21T13:50:00Z', now), '1h 50m');
  assert.equal(fmtCountdown('2026-12-21T12:04:05Z', now), '4m 05s');
  assert.equal(fmtCountdown('2026-12-21T11:00:00Z', now), '');
  assert.equal(fmtCountdown('0001-01-01T00:00:00Z', now), '');
  assert.deepEqual([fmtCount(999), fmtCount(1234), fmtCount(25000), fmtCount(2500000)], ['999', '1.2k', '25k', '2.5M']);
  assert.deepEqual([stateTone('running'), stateTone('waiting'), stateTone('failed'), stateTone('live'), stateTone('closed')], ['live', 'attention', 'danger', 'ok', 'muted']);
  let n = 0;
  const th = throttle(() => n++, 20);
  th(); th(); th();
  await new Promise((r) => setTimeout(r, 60));
  assert.equal(n, 1);
});

test('closed sessions come last in a search, however well they match', () => {
  const list = [{ t: 'scaffold', closed: true }, { t: 'a new scaffold' }, { t: 'other' }];
  assert.deepEqual(rank('scaffold', list, (x) => [x.t], 50, (x) => x.closed).map((r) => r.item.t), ['a new scaffold', 'scaffold']);
});

test('a session that waits for room on the server is not at work', () => {
  const at = new Date().toISOString();
  const base = { project_id: 'p', state: 'running', created_at: at, updated_at: at };
  const o = buildOverview({ sessions: [{ ...base, id: 'a' }, { ...base, id: 'b', waits_for_room: true }] }, { since: 0 });
  assert.equal(digestSummary(o.digest[0]), '1 working now · 1 waiting for room');
  assert.equal(o.running ?? o.stats?.running, 1);
});
