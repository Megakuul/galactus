// Run: nix shell nixpkgs#nodejs -c node --test internal/web/test/
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { renderHTML, parse, safeHref } from '../ui/static/js/lib/markdown.js';

const md = (s) => renderHTML(s);

test('headings, paragraphs, emphasis', () => {
  assert.equal(md('# Title\n\nSome *em* and **strong** and ~~gone~~.'),
    '<h1>Title</h1><p>Some <em>em</em> and <strong>strong</strong> and <del>gone</del>.</p>');
  assert.equal(md('Title\n====='), '<h1>Title</h1>');
  assert.equal(md('Sub\n---'), '<h2>Sub</h2>');
  assert.equal(md('### closed ###'), '<h3>closed</h3>');
});

test('raw HTML stays text', () => {
  assert.equal(md('<script>alert(1)</script>'), '<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>');
  assert.equal(md('<img src=x onerror=alert(1)>'), '<p>&lt;img src=x onerror=alert(1)&gt;</p>');
  assert.equal(md('**<b>x</b>**'), '<p><strong>&lt;b&gt;x&lt;/b&gt;</strong></p>');
});

test('links: safe schemes only', () => {
  assert.equal(md('[ok](https://example.com "T")'),
    '<p><a href="https://example.com" title="T" target="_blank" rel="noopener noreferrer">ok</a></p>');
  assert.equal(md('[x](javascript:alert(1))'), '<p>x</p>');
  assert.equal(md('[x](<JaVa\tScRiPt:alert(1)>)'), '<p>x</p>');
  assert.equal(md('[x](data:text/html,hi)'), '<p>x</p>');
  assert.equal(md('[x](//evil.example)'), '<p>x</p>');
  assert.equal(md('[rel](/projects/1)'), '<p><a href="/projects/1">rel</a></p>');
  assert.equal(md('[q](x" onmouseover="y)'), '<p>[q](x&quot; onmouseover=&quot;y)</p>');
  assert.equal(safeHref('mailto:a@b.c'), 'mailto:a@b.c');
  assert.equal(safeHref('vbscript:x'), null);
});

test('autolinks and bare URLs', () => {
  assert.equal(md('see <https://a.b/c>'), '<p>see <a href="https://a.b/c" target="_blank" rel="noopener noreferrer">https://a.b/c</a></p>');
  assert.equal(md('go to https://github.com/o/r/pull/3.'),
    '<p>go to <a href="https://github.com/o/r/pull/3" target="_blank" rel="noopener noreferrer">https://github.com/o/r/pull/3</a>.</p>');
});

test('images become links, never loads', () => {
  assert.equal(md('![shot](https://x.y/a.png)'),
    '<p><a href="https://x.y/a.png" target="_blank" rel="noopener noreferrer" class="md-image-link">shot</a></p>');
});

test('inline code keeps markup literal', () => {
  assert.equal(md('use `a *b* <c>` here'), '<p>use <code>a *b* &lt;c&gt;</code> here</p>');
  assert.equal(md('``code with ` tick``'), '<p><code>code with ` tick</code></p>');
});

test('snake_case is not emphasis', () => {
  assert.equal(md('call my_func_name now'), '<p>call my_func_name now</p>');
  assert.equal(md('_em_ text'), '<p><em>em</em> text</p>');
});

test('fenced and indented code', () => {
  assert.equal(md('```go\nfunc main() {}\n<b>\n```'), '<pre data-lang="go"><code>func main() {}\n&lt;b&gt;</code></pre>');
  assert.equal(md('~~~\nx\n~~~'), '<pre><code>x</code></pre>');
  assert.equal(md('    indented\n    code'), '<pre><code>indented\ncode</code></pre>');
  // unterminated fence runs to the end
  assert.equal(md('```\nopen'), '<pre><code>open</code></pre>');
});

test('lists: tight, nested, ordered, tasks', () => {
  assert.equal(md('- a\n- b'), '<ul><li><span class="md-tight">a</span></li><li><span class="md-tight">b</span></li></ul>');
  assert.equal(md('1. one\n2. two'), '<ol><li><span class="md-tight">one</span></li><li><span class="md-tight">two</span></li></ol>');
  assert.equal(md('3. three'), '<ol start="3"><li><span class="md-tight">three</span></li></ol>');
  assert.equal(md('- a\n  - b\n- c'),
    '<ul><li><span class="md-tight">a</span><ul><li><span class="md-tight">b</span></li></ul></li><li><span class="md-tight">c</span></li></ul>');
  assert.equal(md('- [ ] todo\n- [x] done'),
    '<ul><li class="md-task"><input type="checkbox" disabled><span class="md-tight">todo</span></li><li class="md-task"><input type="checkbox" disabled checked><span class="md-tight">done</span></li></ul>');
  assert.equal(md('- a\n\n- b'), '<ul><li><p>a</p></li><li><p>b</p></li></ul>');
  assert.equal(md('- a\n\npara'), '<ul><li><span class="md-tight">a</span></li></ul><p>para</p>');
  assert.equal(md('- a\nlazy'), '<ul><li><span class="md-tight">a\nlazy</span></li></ul>');
});

test('blockquote', () => {
  assert.equal(md('> quoted\n> more'), '<blockquote><p>quoted\nmore</p></blockquote>');
});

test('tables with alignment and escaped pipes', () => {
  assert.equal(md('| a | b |\n|:--|--:|\n| 1 | `x|y` |\n| 2 \\| 3 |'),
    '<div class="md-table"><table><thead><tr><th class="md-left">a</th><th class="md-right">b</th></tr></thead>' +
    '<tbody><tr><td class="md-left">1</td><td class="md-right"><code>x|y</code></td></tr>' +
    '<tr><td class="md-left">2 | 3</td><td class="md-right"></td></tr></tbody></table></div>');
});

test('rules and hard breaks', () => {
  assert.equal(md('a\n\n***\n\nb'), '<p>a</p><hr><p>b</p>');
  assert.equal(md('line  \nnext'), '<p>line<br>next</p>');
  assert.equal(md('line\\\nnext'), '<p>line<br>next</p>');
});

test('escapes', () => {
  assert.equal(md('\\*not em\\*'), '<p>*not em*</p>');
});

test('pathological input terminates quickly', () => {
  const t = Date.now();
  md('*'.repeat(5000) + '[' .repeat(3000) + '`'.repeat(2000));
  md('- '.repeat(2000));
  md('> '.repeat(500) + 'x');
  assert.ok(Date.now() - t < 3000, 'took too long');
});

test('parse returns typed nodes only', () => {
  const tree = parse('# h\n\ntext [l](https://a.b)');
  const types = new Set();
  const walk = (n) => { types.add(n.type); (n.children || []).forEach(walk); (n.items || []).forEach((i) => i.children.forEach(walk)); };
  tree.forEach(walk);
  for (const t of types) assert.ok(['heading', 'paragraph', 'text', 'link'].includes(t), t);
});
