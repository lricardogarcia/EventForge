// A narrated tour of EventForge on a disposable stack with synthetic data.
//   node scripts/demo.mjs          run it and remove everything
//   node scripts/demo.mjs --keep   leave the stack running to explore it
import assert from 'node:assert/strict';
import { Client, Stack, until } from '../test/lib/stack.mjs';

const keep = process.argv.includes('--keep');
const stack = new Stack({
  name: 'eventforge-demo', webPort: 4850, apiPort: 4851,
  env: { RETRY_MIN_DELAY: '500ms', RETRY_BASE_DELAY: '1s', RETRY_MAX_DELAY: '3s', WORKER_LEASE: '18s', NATS_ACK_WAIT: '20s', WORKER_HTTP_TIMEOUT: '8s' },
});

const step = (text) => console.log(`\n== ${text}`);
const say = (text) => console.log(`   ${text}`);
const timeline = (d) => d.attempts.map((a) => `${a.number}:${a.http_status ?? a.error_class ?? a.status}`).join('  ');
let finished = false;

try {
  step('Starting a fresh stack (the first build takes a few minutes)');
  await stack.up();
  const owner = await stack.bootstrap('owner@example.com');
  const client = new Client(stack.apiUrl, stack.webUrl);
  await client.login(owner.email, owner.password);
  const project = async (name, path, extra) => {
    const p = await client.project(owner.organizationId, name);
    p.ep = await p.endpoint(`http://receiver:8090${path}`, { name, ...extra });
    return p;
  };
  const deliver = async (p, status, opts) => {
    const { body } = await p.send(opts);
    return p.settled((await p.deliveryOf(body.event_id)).id, status);
  };
  say(`dashboard: ${stack.webUrl}`);

  step('1. An event is stored, queued, signed and delivered');
  const orders = await project('Orders', '/ok');
  const first = await orders.send({ key: 'order-1001' });
  say(`POST /events answered ${first.status} with event ${first.body.event_id}`);
  const d = await orders.settled((await orders.deliveryOf(first.body.event_id)).id, 'succeeded');
  say(`delivery ${d.id}: ${d.status}`);
  say((await stack.receiver('verify', d.id, { input: orders.ep.signing_secret + '\n' })).trim());

  step('2. Repeating a request does not create a second event');
  const again = await orders.send({ key: 'order-1001' });
  assert.equal(again.body.event_id, first.body.event_id);
  say(`same key, same body: ${again.status}, same event`);
  const conflict = await orders.send({ key: 'order-1001', payload: { order_id: 'changed' } });
  assert.equal(conflict.status, 409);
  say(`same key, other body: ${conflict.status} ${conflict.body.error.code}`);

  step('3. A receiver that fails twice gets three attempts');
  const flaky = await project('Flaky receiver', '/fail/2');
  say(`attempts ${timeline(await deliver(flaky, 'succeeded'))}`);

  step('4. A permanent rejection is not retried');
  const rejecting = await project('Rejecting receiver', '/status/400');
  say(`attempts ${timeline(await deliver(rejecting, 'failed_terminal'))}`);

  step('5. A dead-lettered delivery is replayed after the receiver is repaired');
  const broken = await project('Broken receiver', '/status/503', { max_attempts: 3 });
  const dead = await deliver(broken, 'dead_lettered');
  say(`attempts ${timeline(dead)}, then ${dead.status}`);
  await client.call('PATCH', `/projects/${broken.id}/endpoints/${broken.ep.endpoint.id}`, { url: 'http://receiver:8090/ok' });
  const replay = await client.call('POST', `/projects/${broken.id}/deliveries/${dead.id}/replay`, undefined, { 'Idempotency-Key': 'replay-1' });
  const replayed = await broken.settled(replay.delivery_id, 'succeeded');
  say(`replay ${replayed.id}: ${replayed.status}; the original is still ${(await broken.delivery(dead.id)).status}`);

  step('6. The broker stops, and events are still accepted');
  await stack.compose(['stop', 'nats']);
  const accepted = [];
  for (let i = 0; i < 20; i++) accepted.push((await orders.send()).status);
  assert.ok(accepted.every((s) => s === 202));
  say('20 events answered 202 while NATS was down');
  await stack.compose(['start', 'nats']);
  await until('all events to be delivered', async () => (await stack.sql(`SELECT count(*) FROM deliveries WHERE project_id='${orders.id}' AND status<>'succeeded'`)) === '0', { timeout: 120_000 });
  say('NATS is back, and all 20 were delivered');

  step('7. A worker is killed in the middle of a request');
  const slow = await project('Slow receiver', '/slow/6000');
  const { body } = await slow.send();
  const victim = await slow.deliveryOf(body.event_id);
  await until('the request to start', async () => (await slow.delivery(victim.id)).status === 'processing');
  await stack.compose(['kill', '-s', 'SIGKILL', 'worker']);
  await stack.compose(['up', '-d', '--no-build', 'worker']);
  const recovered = await slow.settled(victim.id, 'succeeded', { timeout: 120_000 });
  say(`attempts ${recovered.attempts.map((a) => `${a.number}:${a.status}`).join('  ')}`);
  say('the first outcome is recorded as unknown: the receiver may have seen that request');

  finished = true;
  console.log('\nEvery step behaved as described.');
  if (keep) {
    console.log(`\nThe stack is still running.
  Dashboard  ${stack.webUrl}
  Email      ${owner.email}
  Password   ${owner.password}   (random, for this disposable stack only)
Remove it with:
  docker compose -p ${stack.name} down -v`);
  }
} finally {
  if (!keep || !finished) await stack.destroy();
}
