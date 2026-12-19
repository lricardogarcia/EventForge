// Drives a disposable EventForge stack and its HTTP API. Zero dependencies, so
// it runs on any machine with Docker and Node.js 20 or newer.
import { execFile, spawn } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

export const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
export { sleep };

/** Polls fn until it returns a truthy value. */
export async function until(what, fn, { timeout = 60_000, every = 200 } = {}) {
  const deadline = Date.now() + timeout;
  let last;
  for (;;) {
    try {
      last = await fn();
      if (last) return last;
    } catch (err) {
      last = err;
    }
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}; last: ${last?.stack ?? JSON.stringify(last)}`);
    await sleep(every);
  }
}

/** Runs a command and resolves with stdout; rejects with stderr attached. */
export function run(cmd, args, { input, env, allowFailure = false } = {}) {
  return new Promise((resolve, reject) => {
    const child = execFile(cmd, args, { cwd: root, env: { ...process.env, ...env }, maxBuffer: 512 << 20 }, (err, stdout, stderr) => {
      if (allowFailure) return resolve({ code: err ? (err.code ?? 1) : 0, stdout, stderr });
      if (err) return reject(new Error(`${cmd} ${args.join(' ')}\n${stderr || stdout}`));
      resolve(stdout);
    });
    if (input !== undefined) child.stdin.end(input);
  });
}

export class Stack {
  constructor({ name, webPort, apiPort, env = {}, files = ['compose.yaml'] }) {
    this.name = name;
    this.webUrl = `http://localhost:${webPort}`;
    this.apiUrl = `http://127.0.0.1:${apiPort}`;
    this.dir = mkdtempSync(join(tmpdir(), 'eventforge-'));
    this.files = files;
    this.secrets = {
      POSTGRES_PASSWORD: 'p' + randomBytes(16).toString('hex'),
      NATS_PASSWORD: 'n' + randomBytes(16).toString('hex'),
      EVENTFORGE_MASTER_KEYS: '1:' + randomBytes(32).toString('base64'),
      GRAFANA_ADMIN_PASSWORD: 'g' + randomBytes(16).toString('hex'),
    };
    const vars = { ...this.secrets, APP_ENV: 'development', WEB_PORT: webPort, API_PORT: apiPort, ...env };
    writeFileSync(join(this.dir, 'env'), Object.entries(vars).map(([k, v]) => `${k}=${v}\n`).join(''), { mode: 0o600 });
  }

  get composeArgs() {
    return ['compose', '-p', this.name, '--env-file', join(this.dir, 'env'), ...this.files.flatMap((f) => ['-f', f])];
  }

  compose(args, opts) {
    return run('docker', [...this.composeArgs, ...args], opts);
  }

  async up(services = [], { build = true } = {}) {
    await this.compose(['down', '-v', '--remove-orphans']);
    await this.compose(['up', '-d', '--wait', ...(build ? ['--build'] : []), ...services]);
  }

  async destroy() {
    await this.compose(['down', '-v', '--remove-orphans', '--timeout', '5']);
    rmSync(this.dir, { recursive: true, force: true });
  }

  cli(args, { input, allowFailure } = {}) {
    return this.compose(['run', '--rm', '-T', 'cli', ...args], { input: input ?? '', allowFailure });
  }

  async bootstrap(email = 'owner@example.com', password = 'pw-' + randomBytes(12).toString('hex')) {
    const out = await this.cli(['bootstrap', '--email', email, '--organization', 'Acme Test', '--password-stdin'], { input: password + '\n' });
    return { email, password, organizationId: out.match(/organization_id=(\S+)/)[1] };
  }

  async sql(query) {
    return (await this.compose(['exec', '-T', 'postgres', 'psql', '-U', 'eventforge', '-d', 'eventforge', '-Atc', query])).trim();
  }

  /** Talks to the receiver from inside its container; it has no published port. */
  async receiver(...args) {
    const opts = typeof args.at(-1) === 'object' ? args.pop() : {};
    const out = await this.compose(['exec', '-T', 'receiver', '/receiver', 'inspect', ...args], opts);
    try {
      return JSON.parse(out);
    } catch {
      return out;
    }
  }

  waitReady() {
    return until('API readiness', async () => (await fetch(`${this.apiUrl}/health/ready`)).ok);
  }
}

export class ApiError extends Error {
  constructor(status, body) {
    super(`HTTP ${status}: ${JSON.stringify(body)}`);
    this.status = status;
    this.body = body;
  }
}

/** Dashboard session client. Sends the Origin header browsers would send. */
export class Client {
  constructor(apiUrl, origin) {
    this.base = `${apiUrl}/api/v1`;
    this.origin = origin;
    this.cookie = '';
  }

  async call(method, path, body, headers = {}) {
    const res = await fetch(this.base + path, {
      method,
      headers: { Origin: this.origin, Cookie: this.cookie, ...(body ? { 'Content-Type': 'application/json' } : {}), ...headers },
      body: body && JSON.stringify(body),
    });
    const cookie = res.headers.getSetCookie().find((c) => c.includes('ef_session='));
    if (cookie) this.cookie = cookie.split(';')[0];
    const text = await res.text();
    const json = text ? JSON.parse(text) : null;
    if (!res.ok) throw new ApiError(res.status, json);
    return json;
  }

  login(email, password) {
    return this.call('POST', '/auth/login', { email, password });
  }

  /** Creates a project with one write key, ready for ingestion. */
  async project(orgId, name) {
    const project = await this.call('POST', `/organizations/${orgId}/projects`, { name });
    const { token } = await this.call('POST', `/projects/${project.id}/api-keys`, { name: 'test key', scopes: ['events:write'] });
    return new Project(this, project, token);
  }
}

export class Project {
  constructor(client, project, token) {
    Object.assign(this, { client, id: project.id, project, token });
  }

  endpoint(url, extra = {}) {
    return this.client.call('POST', `/projects/${this.id}/endpoints`, { name: 'receiver', url, ...extra });
  }

  /** Sends one event and returns the raw response, whatever its status. */
  async send({ key = randomUUID(), type = 'order.created', payload = { order_id: 'demo-123' } } = {}) {
    const res = await fetch(`${this.client.base}/projects/${this.id}/events`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${this.token}`, 'Content-Type': 'application/json', 'Idempotency-Key': key },
      body: JSON.stringify({ type, payload }),
    });
    return { status: res.status, body: await res.json(), key };
  }

  deliveries(query = '') {
    return this.client.call('GET', `/projects/${this.id}/deliveries${query}`);
  }

  delivery(id) {
    return this.client.call('GET', `/projects/${this.id}/deliveries/${id}`);
  }

  async deliveryOf(eventId) {
    return (await this.client.call('GET', `/projects/${this.id}/events/${eventId}`)).deliveries[0];
  }

  settled(deliveryId, status, opts) {
    return until(`delivery ${deliveryId} to be ${status}`, async () => {
      const d = await this.delivery(deliveryId);
      return d.status === status && d;
    }, opts);
  }
}

export { randomUUID, spawn };
