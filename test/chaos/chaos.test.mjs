// Fault injection against a real, disposable Compose stack.
//   node --test test/chaos/chaos.test.mjs
import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { Client, Stack, randomUUID, run, sleep, until } from '../lib/stack.mjs';

const stack = new Stack({
  name: 'eventforge-chaos', webPort: 4830, apiPort: 4831,
  env: {
    RETRY_MIN_DELAY: '200ms', RETRY_BASE_DELAY: '1s', RETRY_MAX_DELAY: '2s',
    WORKER_HTTP_TIMEOUT: '4s', WORKER_LEASE: '14s', NATS_ACK_WAIT: '14s',
    SCHEDULER_QUEUED_STALE_AFTER: '8s',
  },
});
const services = ['api', 'publisher', 'scheduler', 'worker', 'receiver'];
const payloadMarker = 'payload-marker-' + randomUUID();
const sensitive = [payloadMarker]; // must never show up in logs
let owner, client;

before(async () => {
  await stack.up(services);
  owner = await stack.bootstrap();
  client = new Client(stack.apiUrl, stack.webUrl);
  await client.login(owner.email, owner.password);
  sensitive.push(owner.password, ...Object.values(stack.secrets), stack.secrets.EVENTFORGE_MASTER_KEYS.slice(2));
}, { timeout: 600_000 });

after(() => stack.destroy(), { timeout: 120_000 });

async function project(name, path, extra) {
  const p = await client.project(owner.organizationId, name);
  const ep = await p.endpoint(`http://receiver:8090${path}`, extra);
  sensitive.push(p.token, ep.signing_secret);
  return Object.assign(p, { ep });
}

async function accept(p, n, opts = {}) {
  const out = [];
  for (let i = 0; i < n; i += 25) {
    out.push(...await Promise.all(Array.from({ length: Math.min(25, n - i) }, () => p.send({ payload: { marker: payloadMarker }, ...opts }))));
  }
  for (const r of out) assert.equal(r.status, 202, JSON.stringify(r.body));
  return out.map((r) => r.body.event_id);
}

const countByStatus = async (p, status) =>
  Number(await stack.sql(`SELECT count(*) FROM deliveries WHERE project_id='${p.id}' AND status='${status}'`));

test('bootstrap works once and refuses to run again', async () => {
  const again = await stack.cli(['bootstrap', '--email', 'evil@example.com', '--organization', 'X', '--password-stdin'], { input: 'another-long-password\n', allowFailure: true });
  assert.notEqual(again.code, 0);
  assert.match(again.stderr, /already exists/);
});

test('a signed webhook reaches the receiver and verifies', async () => {
  const p = await project('signed', '/ok');
  const [event] = await accept(p, 1);
  const d = await p.deliveryOf(event);
  await p.settled(d.id, 'succeeded');
  assert.match(await stack.receiver('verify', d.id, { input: p.ep.signing_secret + '\n' }), /attempt 1: signature valid/);
  await assert.rejects(stack.receiver('verify', d.id, { input: 'whsec_wrong\n' }), /does not match/);
});

test('broker outage: events are accepted, then drained without loss', async () => {
  const p = await project('broker-outage', '/ok');
  await stack.compose(['stop', 'nats']);
  await accept(p, 50);
  assert.equal(await countByStatus(p, 'queued'), 50);
  assert.equal((await fetch(`${stack.apiUrl}/health/ready`)).status, 200, 'API readiness must not depend on the broker');
  await stack.compose(['start', 'nats']);
  await until('backlog to drain', async () => await countByStatus(p, 'succeeded') === 50);
});

test('broker volume loss: queued deliveries are notified again', async () => {
  const p = await project('broker-wipe', '/ok');
  await stack.compose(['stop', 'worker']);
  await accept(p, 20);
  await until('outbox to be published', async () => await stack.sql(`SELECT count(*) FROM outbox_messages WHERE state <> 'published'`) === '0');
  await stack.compose(['rm', '-sf', 'nats']);
  await run('docker', ['volume', 'rm', `${stack.name}_nats-data`]);
  await stack.compose(['up', '-d', '--wait', '--no-deps', 'nats']);
  await stack.compose(['start', 'worker']);
  await until('lost notifications to be replaced', async () => await countByStatus(p, 'succeeded') === 20, { timeout: 90_000 });
  assert.match(await stack.compose(['logs', '--no-color', 'scheduler']), /stale queued deliveries notified again/);
});

test('worker killed mid-request: lease recovery, unknown attempt, then success', async () => {
  const p = await project('worker-kill', '/slow/3000');
  const [event] = await accept(p, 1);
  const d = await p.deliveryOf(event);
  await until('the request to be in flight', async () => (await stack.receiver('stats')).in_flight === 1);
  await stack.compose(['kill', '-s', 'KILL', 'worker']);
  assert.equal((await p.delivery(d.id)).status, 'processing');
  await stack.compose(['start', 'worker']);
  const done = await p.settled(d.id, 'succeeded', { timeout: 90_000 });
  assert.deepEqual(done.attempts.map((a) => a.status), ['unknown', 'succeeded']);
  assert.equal(done.attempts[0].error_class, 'lease_expired');
  assert.equal((await stack.receiver('requests', d.id)).length, 2, 'the receiver saw the delivery twice: at-least-once');
});

test('graceful worker stop finishes the attempt in flight', async () => {
  const p = await project('worker-stop', '/slow/3000');
  const [event] = await accept(p, 1);
  const d = await p.deliveryOf(event);
  await until('the attempt to start', async () => (await p.delivery(d.id)).status === 'processing');
  await stack.compose(['stop', 'worker']);
  const done = await p.delivery(d.id);
  assert.equal(done.status, 'succeeded');
  assert.equal(done.attempt_count, 1);
  await stack.compose(['start', 'worker']);
});

test('database outage: never 202, and the same key succeeds afterwards', async () => {
  const p = await project('db-outage', '/ok');
  await stack.compose(['stop', 'postgres']);
  const key = randomUUID();
  const down = await p.send({ key });
  assert.equal(down.status, 503, JSON.stringify(down.body));
  assert.equal(down.body.error.code, 'unavailable');
  assert.equal((await fetch(`${stack.apiUrl}/health/ready`)).status, 503);
  assert.equal((await fetch(`${stack.apiUrl}/health/live`)).status, 200);
  await stack.compose(['start', 'postgres']);
  await stack.waitReady();
  assert.equal(await stack.sql(`SELECT count(*) FROM events WHERE project_id='${p.id}'`), '0');
  const up = await p.send({ key });
  assert.equal(up.status, 202);
  assert.equal(up.body.duplicate, false);
  await p.settled((await p.deliveryOf(up.body.event_id)).id, 'succeeded');
});

test('database lost while a request is in flight: nothing gets stuck', async () => {
  const p = await project('db-midflight', '/slow/2500');
  const events = await accept(p, 5);
  await until('requests to be in flight', async () => (await stack.receiver('stats')).in_flight >= 5);
  await stack.compose(['kill', '-s', 'KILL', 'postgres']);
  await sleep(4000); // responses arrive while the database is down
  await stack.compose(['start', 'postgres']);
  await stack.waitReady();
  await until('every delivery to settle', async () => await countByStatus(p, 'succeeded') === events.length, { timeout: 90_000 });
});

test('three workers, two publishers, two schedulers: no overlapping delivery', async () => {
  await stack.compose(['up', '-d', '--wait', '--no-recreate', '--scale', 'worker=3', '--scale', 'publisher=2', '--scale', 'scheduler=2', ...services]);
  const p = await project('scaled', '/fail/1');
  await stack.receiver('reset');
  await accept(p, 400);
  await until('all deliveries to succeed', async () => await countByStatus(p, 'succeeded') === 400, { timeout: 120_000 });
  const s = await stack.receiver('stats');
  assert.equal(s.unique_deliveries, 400);
  assert.equal(s.overlapping_same_delivery, 0);
  assert.equal(s.requests, 800, 'exactly one failure and one success each');
  const workers = await stack.sql(`SELECT count(DISTINCT worker_id) FROM delivery_attempts WHERE project_id='${p.id}'`);
  assert.equal(workers, '3', 'every replica took part');
  await stack.compose(['up', '-d', '--wait', '--no-recreate', '--scale', 'worker=1', '--scale', 'publisher=1', '--scale', 'scheduler=1', ...services]);
});

test('backup and restore preserve data and credentials', async () => {
  const p = await project('backup', '/ok');
  const [event] = await accept(p, 1);
  await p.settled((await p.deliveryOf(event)).id, 'succeeded');
  const before = await stack.sql('SELECT count(*) FROM events');
  await stack.compose(['exec', '-T', 'postgres', 'pg_dump', '-U', 'eventforge', '-d', 'eventforge', '-Fc', '-f', '/tmp/backup.dump']);
  await stack.compose(['stop', 'api', 'publisher', 'scheduler', 'worker']);
  await stack.compose(['exec', '-T', 'postgres', 'dropdb', '-U', 'eventforge', '--force', 'eventforge']);
  await stack.compose(['exec', '-T', 'postgres', 'createdb', '-U', 'eventforge', 'eventforge']);
  await stack.compose(['exec', '-T', 'postgres', 'pg_restore', '-U', 'eventforge', '-d', 'eventforge', '--exit-on-error', '/tmp/backup.dump']);
  await stack.compose(['start', 'api', 'publisher', 'scheduler', 'worker']);
  await stack.waitReady();
  assert.equal(await stack.sql('SELECT count(*) FROM events'), before);
  const fresh = new Client(stack.apiUrl, stack.webUrl);
  await fresh.login(owner.email, owner.password);
  const [next] = await accept(p, 1); // API key and encrypted signing secret still work
  const d = await p.deliveryOf(next);
  await p.settled(d.id, 'succeeded');
  assert.match(await stack.receiver('verify', d.id, { input: p.ep.signing_secret + '\n' }), /signature valid/);
});

test('down and up again keeps every record', async () => {
  const before = await stack.sql('SELECT count(*) FROM deliveries');
  await stack.compose(['down']);
  await stack.compose(['up', '-d', '--wait', ...services]);
  assert.equal(await stack.sql('SELECT count(*) FROM deliveries'), before);
});

test('unsafe or incomplete configuration refuses to start', async () => {
  const start = (env) => stack.compose(['run', '--rm', '-T', '--no-deps', ...Object.entries(env).flatMap(([k, v]) => ['-e', `${k}=${v}`]), 'api', 'api'], { allowFailure: true, input: '' });
  const cases = [
    [{ EVENTFORGE_MASTER_KEYS: '' }, /EVENTFORGE_MASTER_KEYS is required/],
    [{ EVENTFORGE_MASTER_KEYS: 'CHANGE_ME' }, /placeholder/],
    [{ DATABASE_URL: '' }, /DATABASE_URL is required/],
    [{ APP_ENV: 'production' }, /DEV_WEBHOOK_ALLOWLIST must not be set/],
    [{ DEV_WEBHOOK_ALLOWLIST: '169.254.169.254:80' }, /wildcards and IP addresses are refused/],
  ];
  await Promise.all(cases.map(async ([env, expected]) => {
    const r = await start(env);
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, expected);
    for (const s of sensitive) assert.ok(!r.stderr.includes(s), 'configuration errors must not echo secrets');
  }));
});

test('no credential or payload appears in any log', async () => {
  sensitive.push(client.cookie.split('=')[1]);
  const logs = await stack.compose(['logs', '--no-color']);
  assert.ok(logs.length > 1000);
  for (const s of sensitive) assert.ok(!logs.includes(s), `leaked value starting with ${s.slice(0, 6)}`);
});
