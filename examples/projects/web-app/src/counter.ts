// The app's only state: a counter with bounded steps. Kept free of I/O so
// it is tested without a server.

export const MAX_STEP = 100;

export class Counter {
  #value = 0;

  get value(): number {
    return this.#value;
  }

  /** Adds step (an integer from -MAX_STEP to MAX_STEP) and returns the new value. */
  add(step: number): number {
    if (!Number.isInteger(step) || Math.abs(step) > MAX_STEP) {
      throw new RangeError(`step must be an integer between -${MAX_STEP} and ${MAX_STEP}`);
    }
    this.#value += step;
    return this.#value;
  }
}
