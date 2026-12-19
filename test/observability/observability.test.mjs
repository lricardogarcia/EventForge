// Proves that telemetry arrives: starts the stack with the observability
// override, sends traffic and reads it back through Grafana.
//   node --test test/observability/observability.test.mjs
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { after, before, test } from 'node:test';
import { Client, Stack, root, until } from '../lib/stack.mjs';

const GRAFANA_PORT = 4872;
const stack = new Stack({
  name: 'eventforge-obs', webPort: 4870, apiPort: 4871, files: ['compose.yaml', 'compose.observability.yaml'],
  env: { GRAFANA_PORT, RETRY_MIN_DELAY: '200ms', RETRY_BASE_DELAY: '400ms', RETRY_MAX_DELAY: '1s' },
});
let project, dead;

async function grafana(path) {
  const res = await fetch(`http://127.0.0.1:${GRAFANA_PORT}${path}`, {
    headers: { Authorization: 'Basic ' + Buffer.from(`admin:${stack.secrets.GRAFANA_ADMIN_PASSWORD}`).toString('base64') },
    signal: AbortSignal.timeout(10_000),
  });
  if (!res.ok) throw new Error(`${path}: HTTP ${res.status} ${await res.text()}`);
  return res.json();
}
const promql = async (expr) => (await grafana(`/api/datasources/proxy/uid/prometheus/api/v1/query?query=${encodeURIComponent(expr)}`)).data.result;
const value = async (expr) => Number((await promql(expr))[0]?.value[1] ?? NaN);

before(async () => {
  await stack.up(['api', 'publisher', 'scheduler', 'worker', 'receiver', 'grafana', 'otel-collector', 'tempo', 'prometheus']);
  const owner = await stack.bootstrap();
  const client = new Client(stack.apiUrl, stack.webUrl);
  await client.login(owner.email, owner.password);
  project = await client.project(owner.organizationId, 'Telemetry');
  await project.endpoint('http://receiver:8090/ok');
  await project.endpoint('http://receiver:8090/status/503', { name: 'broken', max_attempts: 2 });
  let event;
  for (let i = 0; i < 25; i++) event = (await project.send({ key: `event-${i}` })).body.event_id;
  await project.send({ key: 'event-0' });
  await until('all deliveries to finish', async () => (await stack.sql('SELECT count(*) FROM deliveries WHERE completed_at IS NULL')) === '0');
  const { deliveries } = await project.client.call('GET', `/projects/${project.id}/events/${event}`);
  dead = deliveries.find((d) => d.status === 'dead_lettered');
}, { timeout: 900_000 });

after(() => stack.destroy(), { timeout: 120_000 });

test('counters match what was persisted', async () => {
  const expected = {
    'sum(eventforge_events_accepted_total)': 25,
    'sum(eventforge_events_duplicate_total)': 1,
    'sum(eventforge_outbox_published_total)': 75,
    'sum(eventforge_delivery_attempts_total{success="true"})': 25,
    'sum(eventforge_delivery_attempts_total{success="false"})': 50,
    'sum(eventforge_delivery_outcomes_total{status="dead_lettered"})': 25,
    'max(eventforge_deliveries_current{status="dead_lettered"})': 25,
    'max(eventforge_outbox_backlog)': 0,
    'sum(eventforge_delivery_latency_seconds_count)': 25,
  };
  for (const [expr, want] of Object.entries(expected)) {
    await until(`${expr} = ${want}`, async () => (await value(expr)) === want);
  }
});

test('one trace follows a delivery from the API request to the last retry', async () => {
  const query = encodeURIComponent(`{ span.eventforge.delivery_id = "${dead.id}" }`);
  const found = await until('the trace', async () => {
    const { traces } = await grafana(`/api/datasources/proxy/uid/tempo/api/search?q=${query}&limit=5`);
    return traces?.length && traces;
  }, { timeout: 90_000, every: 1000 });
  assert.equal(found.length, 1, 'every attempt belongs to the same trace');
  const { trace } = await grafana(`/api/datasources/proxy/uid/tempo/api/v2/traces/${found[0].traceID}`);
  const services = new Set(trace.resourceSpans.flatMap((r) => r.resource.attributes.filter((a) => a.key === 'service.name').map((a) => a.value.stringValue)));
  for (const s of ['eventforge-api', 'eventforge-publisher', 'eventforge-worker']) assert.ok(services.has(s), `${s} is missing from ${[...services]}`);
});

test('logs carry the trace id', async () => {
  const logs = await stack.compose(['logs', '--no-log-prefix', 'worker']);
  const line = logs.split('\n').find((l) => l.includes(dead.id));
  assert.match(JSON.parse(line).trace_id, /^[0-9a-f]{32}$/);
});

test('every dashboard query and alert rule works on real series', async () => {
  const { dashboard } = await grafana('/api/dashboards/uid/eventforge');
  const { data } = await grafana('/api/datasources/proxy/uid/prometheus/api/v1/rules');
  const rules = data.groups.flatMap((g) => g.rules);
  assert.equal(rules.length, 7);
  assert.deepEqual(rules.filter((r) => r.health === 'err').map((r) => r.name), []);

  const exprs = dashboard.panels.flatMap((p) => p.targets ?? []).flatMap((t) => t.expr ?? []);
  assert.ok(exprs.length > 30);
  const known = new Set((await grafana('/api/datasources/proxy/uid/prometheus/api/v1/label/__name__/values')).data);
  // Counters of events that this healthy run does not produce.
  const quiet = new Set(['eventforge_outbox_publish_failures_total', 'eventforge_scheduler_leases_recovered_total', 'eventforge_scheduler_redispatched_total', 'eventforge_worker_stale_messages_total']);
  const source = readFileSync(join(root, 'internal/adapters/telemetry/telemetry.go'), 'utf8');
  for (const expr of [...exprs, ...rules.map((r) => r.query)]) {
    await promql(expr.replaceAll('$__rate_interval', '1m'));
    for (const name of expr.match(/eventforge_\w+/g)) {
      const declared = source.includes(`"${name.replace(/_total$/, '').replace(/^eventforge_(\w+?)_/, 'eventforge.$1.')}"`);
      assert.ok(known.has(name) || (quiet.has(name) && declared), `${name} does not exist`);
    }
  }
});

test('the product keeps working without its telemetry', async () => {
  await stack.compose(['stop', 'otel-collector', 'prometheus', 'tempo']);
  assert.equal((await project.send()).status, 202);
});
