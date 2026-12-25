/**
 * Creates a monotonic request generation guard.
 *
 * A caller keeps the ticket returned by next() and applies async results only
 * while isCurrent(ticket) remains true. invalidate() makes every outstanding
 * ticket stale without starting another request.
 *
 * @returns {{
 *   next: () => number,
 *   isCurrent: (ticket: number) => boolean,
 *   invalidate: () => number
 * }}
 */
export function createRequestGeneration() {
  let generation = 0;

  return {
    next() {
      generation += 1;
      return generation;
    },
    isCurrent(ticket) {
      return ticket === generation;
    },
    invalidate() {
      generation += 1;
      return generation;
    },
  };
}
