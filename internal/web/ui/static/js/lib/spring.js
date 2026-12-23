// A damped spring. Unlike an easing curve it can be given a new target or a
// push at any moment and carries on with the speed it has. Pure.

// Quick, with one visible overshoot (damping ratio 0.56).
export const SPRING = { stiffness: 420, damping: 23 };

const STEP = 1 / 240; // seconds; small enough to be stable at any frame rate

export const spring = (value, target = value) => ({ value, target, velocity: 0 });

/** Moves `s` on by `dt` seconds. Returns whether it is still moving. */
export function advance(s, dt, { stiffness, damping } = SPRING, rest = 0.001) {
  for (let left = dt; left > 1e-9; left -= STEP) {
    const t = Math.min(STEP, left);
    s.velocity += (stiffness * (s.target - s.value) - damping * s.velocity) * t;
    s.value += s.velocity * t;
  }
  if (Math.abs(s.target - s.value) > rest || Math.abs(s.velocity) > rest * 20) return true;
  settle(s);
  return false;
}

/** Puts `s` on its target at once. */
export function settle(s) {
  s.value = s.target;
  s.velocity = 0;
}
