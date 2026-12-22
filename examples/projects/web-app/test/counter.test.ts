import { test } from "node:test";
import assert from "node:assert/strict";
import { Counter, MAX_STEP } from "../src/counter.js";

test("counter adds bounded integer steps", () => {
  const c = new Counter();
  assert.equal(c.add(5), 5);
  assert.equal(c.add(-2), 3);
  assert.throws(() => c.add(MAX_STEP + 1), RangeError);
  assert.throws(() => c.add(1.5), RangeError);
  assert.throws(() => c.add(Number.NaN), RangeError);
  assert.equal(c.value, 3);
});
