import test from 'node:test';
import assert from 'node:assert/strict';
import { createRequestGeneration } from '../src/utils/requestGeneration.js';

test('new request invalidates the previous ticket', () => {
  const requests = createRequestGeneration();
  const first = requests.next();
  const second = requests.next();

  assert.notEqual(first, second);
  assert.equal(requests.isCurrent(first), false);
  assert.equal(requests.isCurrent(second), true);
});

test('invalidate makes every in-flight ticket stale', () => {
  const requests = createRequestGeneration();
  const first = requests.next();
  const second = requests.next();

  requests.invalidate();

  assert.equal(requests.isCurrent(first), false);
  assert.equal(requests.isCurrent(second), false);
});

test('tickets remain monotonic after invalidation', () => {
  const requests = createRequestGeneration();
  const before = requests.next();
  const invalidation = requests.invalidate();
  const after = requests.next();

  assert.ok(invalidation > before);
  assert.ok(after > invalidation);
  assert.equal(requests.isCurrent(after), true);
});

test('only the latest request may publish a result', async () => {
  const requests = createRequestGeneration();
  let resolveFirst;
  let resolveSecond;
  const firstResult = new Promise((resolve) => { resolveFirst = resolve; });
  const secondResult = new Promise((resolve) => { resolveSecond = resolve; });
  const published = [];

  const firstTicket = requests.next();
  const first = firstResult.then((value) => {
    if (requests.isCurrent(firstTicket)) published.push(value);
  });

  const secondTicket = requests.next();
  const second = secondResult.then((value) => {
    if (requests.isCurrent(secondTicket)) published.push(value);
  });

  resolveSecond('new');
  await second;
  resolveFirst('old');
  await first;

  assert.deepEqual(published, ['new']);
});
