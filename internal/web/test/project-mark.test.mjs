import { test } from 'node:test';
import assert from 'node:assert/strict';
import { projectInitials, projectHue, PROJECT_HUES } from '../ui/static/js/lib/project.js';

test('projectInitials: the first letters of the first two words', () => {
  for (const [name, want] of [
    ['Orbit Notes', 'ON'], ['orbit-notes', 'ON'], ['OrbitNotes', 'ON'], ['orbit_notes.app', 'ON'], ['  Homelab   Infra  ', 'HI'],
    ['Galactus', 'G'], ['pathtracer', 'P'], ['API server', 'AS'], ['v2Engine', 'VE'], ['a b c d', 'AB'],
    ['42', '4'], ['ångström units', 'ÅU'], ['日本語', '日'], ['🚀 rocket', 'R'],
    ['', '?'], ['---', '?'], [null, '?'], [undefined, '?'],
  ]) {
    assert.equal(projectInitials(name), want, JSON.stringify(name));
  }
});

test('projectInitials: one letter where there is room for one', () => {
  assert.equal(projectInitials('Orbit Notes', 1), 'O');
  assert.equal(projectInitials('Galactus', 1), 'G');
  assert.equal(projectInitials('', 1), '?');
  // Never nothing, whatever is asked for.
  assert.equal(projectInitials('Orbit Notes', 0), 'O');
});

test('projectHue is stable, from the palette, and spreads', () => {
  assert.equal(projectHue('orbit-notes'), projectHue('orbit-notes'));
  const ids = ['galactus', 'orbit-notes', 'pathtracer', 'homelab-infra', 'birdsong', '06h9qvd375vf97u6sccfgqopdg', '06h9r3n4q1b20cujd7taju3jhg', 'a', 'b', 'c', 'd', 'e'];
  const seen = new Set();
  for (const id of ids) {
    const hue = projectHue(id);
    assert.ok(PROJECT_HUES.includes(hue), `${id}: ${hue}`);
    seen.add(hue);
  }
  assert.ok(seen.size >= 5, `only ${seen.size} hues for ${ids.length} projects`);
  // Nothing to derive from still gives a colour.
  for (const none of ['', null, undefined]) assert.ok(PROJECT_HUES.includes(projectHue(none)));
});

test('the palette has no near-duplicates', () => {
  const sorted = [...PROJECT_HUES].sort((a, b) => a - b);
  for (let i = 0; i < sorted.length; i++) {
    const next = i + 1 < sorted.length ? sorted[i + 1] : sorted[0] + 360;
    assert.ok(next - sorted[i] >= 24, `${sorted[i]} and ${next % 360} are too close`);
  }
});
