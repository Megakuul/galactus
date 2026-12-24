// Where each toast of a stack lies. Pure; ui/toast.js moves them there.

export const VISIBLE = 3; // so many show in a closed deck, the rest is behind them
const GAP = 8;    // between toasts that lie open
const PEEK = 9;   // how far a covered toast looks out from behind the one before it
const SHRINK = 0.05;

/**
 * Closed, the newest toast covers the others and the next two look out behind
 * it. Open, they lie next to each other.
 * @param {number[]} heights newest first
 * @returns {{y: number, scale: number, fade: number, covered: boolean}[]}
 *   y is the distance from the edge the stack hangs on.
 */
export function deck(heights, open) {
  let sum = 0;
  return heights.map((height, i) => {
    if (open || i === 0) {
      const y = sum;
      sum += height + GAP;
      return { y, scale: 1, fade: 1, covered: false };
    }
    const depth = Math.min(i, VISIBLE - 1);
    return { y: depth * PEEK, scale: 1 - depth * SHRINK, fade: i < VISIBLE ? 1 : 0, covered: true };
  });
}

/**
 * How far the stack keeps from the right and the bottom of the window, so that
 * it hides nothing that is used there. Rectangles are {left, right, top, bottom}.
 * @param {{width, height}} view
 * @param {object[]} windows open windows on the right: the stack goes beside them
 * @param {object[]} bars controls at the bottom: the stack goes above them
 */
export function clearOf(view, windows, bars, { margin = 24, width = 380 } = {}) {
  let right = margin;
  for (const w of windows) {
    const beside = view.width - w.left + GAP;
    if (view.width - beside >= width) right = Math.max(right, beside);
  }
  const x2 = view.width - right;
  let bottom = margin;
  for (const b of bars) {
    const near = view.height - b.bottom < 60 && b.top > view.height / 2;
    if (near && b.right > x2 - width && b.left < x2) bottom = Math.max(bottom, view.height - b.top + GAP);
  }
  return { right, bottom };
}
