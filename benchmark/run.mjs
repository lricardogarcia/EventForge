// Measures a disposable single-host stack and records what it saw.
//   node benchmark/run.mjs [--quick]
// Writes benchmark/results/latest.json. Close other programs first: the load
// generator, the stack and the receiver share this computer.
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import { join } from 'node:path';
import { Client, Stack, randomUUID, root, run, sleep, until } from '../test/lib/stack.mjs';

const quick = process.argv.includes('--quick');
const K6 = 'grafana/k6:2.1.0';
const stack = new Stack({
  name: 'eventforge-bench', webPort: 4860, apiPort: 4861,
  env: { API_RATE_LIMIT_RPS: 1000000, API_RATE_LIMIT_BURST: 1000000 },
});
const services = ['api', 'publisher', 'scheduler', 'worker', 'receiver'];
const ENDPOINTS = 4;

const round = (v) => (typeof v === 'number' ? Math.round(v * 100) / 100 : v && typeof v === 'object' && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).map(([k, x]) => [k, round(x)])) : v);

async function load(project, vars) {
  const env = { BASE_URL: 'http://api:4811', PROJECT_ID: project.id, API_KEY: project.token, RUN_ID: randomUUID(), ...vars };
  const out = await run('docker', ['run', '--rm', '-i', '--network', `${stack.name}_edge`, ...Object.keys(env).flatMap((k) => ['-e', k]), K6, 'run', '--quiet', '--no-usage-report', '-'],
    { env: Object.fromEntries(Object.entries(env).map(([k, v]) => [k, String(v)])), input: script });
  return JSON.parse(out.trim().split('\n').at(-1));
}

/** Samples CPU and memory of every container of the stack while fn runs. */
async function observed(fn) {
  const peak = {};
  let running = true;
  const sampler = (async () => {
    const ids = (await stack.compose(['ps', '-q'])).trim().split('\n');
    while (running) {
      const { stdout } = await run('docker', ['stats', '--no-stream', '--format', '{{.Name}} {{.CPUPerc}} {{.MemUsage}}', ...ids], { allowFailure: true });
      for (const line of stdout.trim().split('\n')) {
        const m = line.match(/^eventforge-bench-(\S+) ([\d.]+)% ([\d.]+)([KMG]iB)/);
        if (!m) continue;
        const mib = Number(m[3]) * { KiB: 1 / 1024, MiB: 1, GiB: 1024 }[m[4]];
        const p = (peak[m[1]] ??= { cpu_percent: 0, memory_mib: 0 });
        p.cpu_percent = Math.max(p.cpu_percent, Number(m[2]));
        p.memory_mib = Math.max(p.memory_mib, mib);
      }
    }
  })();
  const result = await fn();
  running = false;
  await sampler;
  return { ...result, peak_usage: peak };
}

const pending = async (p) => Number(await stack.sql(`SELECT count(*) FROM deliveries WHERE project_id='${p.id}' AND completed_at IS NULL`));
const drained = (p) => until('the queue to drain', async () => (await pending(p)) === 0, { timeout: 600_000, every: 250 });

async function deliveryFigures(p) {
  const row = await stack.sql(`
    SELECT json_build_object(
      'deliveries', count(*),
      'succeeded', count(*) FILTER (WHERE d.status='succeeded'),
      'attempts', sum(d.attempt_count),
      'latency_ms', json_build_object(
        'p50', percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM d.completed_at-e.received_at)*1000),
        'p95', percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM d.completed_at-e.received_at)*1000),
        'p99', percentile_cont(0.99) WITHIN GROUP (ORDER BY extract(epoch FROM d.completed_at-e.received_at)*1000)))
    FROM deliveries d JOIN events e ON e.id=d.event_id WHERE d.project_id='${p.id}'`);
  return JSON.parse(row);
}

const script = readFileSync(join(root, 'benchmark', 'k6', 'ingest.js'), 'utf8');

const results = { scenarios: {} };
try {
  await stack.up(services);
  const owner = await stack.bootstrap();
  const client = new Client(stack.apiUrl, stack.webUrl);
  await client.login(owner.email, owner.password);
  const project = async (name, endpoints) => {
    const p = await client.project(owner.organizationId, name);
    for (let i = 0; i < endpoints; i++) await p.endpoint(`http://receiver:8090/ok/${i}`, { name: `receiver ${i + 1}` });
    return p;
  };
  const record = (name, about, result) => {
    results.scenarios[name] = { about, ...round(result) };
    console.log(name, JSON.stringify(round(result)));
  };

  const warm = await project('Warm-up', 1);
  await load(warm, { MODE: 'fixed', ITERATIONS: 2000, VUS: 20 });
  await drained(warm);

  const duration = quick ? '10s' : '60s';
  for (const vus of quick ? [50] : [10, 50, 200]) {
    const p = await project(`Closed ${vus}`, 0);
    record(`ingest_${vus}_clients`, `${vus} clients send as fast as they are answered; no endpoint, so only acceptance is measured`, await observed(() => load(p, { MODE: 'closed', VUS: vus, DURATION: duration })));
  }

  for (const rate of quick ? [100] : [100, 300, 600]) {
    const p = await project(`Open ${rate}`, 1);
    record(`end_to_end_${rate}_per_second`, `${rate} events per second arrive at a fixed rate; one endpoint, one worker`, await observed(async () => {
      const ingest = await load(p, { MODE: 'open', RATE: rate, DURATION: duration });
      const backlog_at_end = await pending(p);
      await drained(p);
      return { ingest, backlog_at_end, delivery: await deliveryFigures(p) };
    }));
  }

  for (const workers of [1, 3]) {
    const p = await project(`Drain ${workers}`, ENDPOINTS);
    await stack.compose(['stop', 'worker']);
    const events = quick ? 1000 : 5000;
    await load(p, { MODE: 'fixed', ITERATIONS: events, VUS: 50 });
    await until('the outbox to drain', async () => (await stack.sql("SELECT count(*) FROM outbox_messages WHERE state <> 'published'")) === '0');
    await stack.compose(['up', '-d', '--no-build', '--scale', `worker=${workers}`, 'worker']);
    await drained(p);
    const [from, to, n, ok] = (await stack.sql(`SELECT extract(epoch FROM min(a.started_at)), extract(epoch FROM max(a.finished_at)), count(DISTINCT a.delivery_id), count(*) FILTER (WHERE a.status='succeeded') FROM delivery_attempts a WHERE a.project_id='${p.id}'`)).split('|').map(Number);
    record(`drain_${workers}_worker${workers > 1 ? 's' : ''}`, `a backlog of ${events * ENDPOINTS} deliveries to ${ENDPOINTS} endpoints is sent by ${workers} worker replica(s)`, { deliveries: n, succeeded: ok, seconds: to - from, deliveries_per_second: n / (to - from) });
    await sleep(1000);
  }
  results.receiver = await stack.receiver('stats');
  const info = JSON.parse(await run('docker', ['info', '--format', '{{json .}}']));
  results.environment = {
    measured_at: new Date().toISOString(),
    cpu: os.cpus()[0].model.trim(), logical_cpus: os.cpus().length, memory_gib: round(os.totalmem() / 2 ** 30),
    os: `${os.type()} ${os.release()}`, docker: info.ServerVersion, docker_cpus: info.NCPU, docker_memory_gib: round(info.MemTotal / 2 ** 30),
    note: 'load generator, stack and receiver on one host; payload of about 1 KiB; PostgreSQL with fsync on',
  };
  const dir = join(root, 'benchmark', 'results');
  mkdirSync(dir, { recursive: true });
  const file = join(dir, quick ? 'quick.json' : 'latest.json');
  writeFileSync(file, JSON.stringify(results, null, 2) + '\n');
  console.log(`written to ${file}`);
} finally {
  await stack.destroy();
}
