// Development tasks for every platform. The Makefile calls this file; on
// Windows run it directly. Needs Docker and Node.js 20 or newer.
import { spawnSync } from 'node:child_process';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const extra = process.argv.slice(3);

function sh(cmd, ...args) {
  console.log(`\n$ ${[cmd, ...args].join(' ')}`);
  const { status, error } = spawnSync(cmd, args, { cwd: root, stdio: 'inherit', env: { ...process.env, MSYS_NO_PATHCONV: '1' } });
  if (error) throw error;
  if (status !== 0) process.exit(status ?? 1);
}
const compose = (...args) => sh('docker', 'compose', ...args);
const toolbox = (...args) => compose('-f', 'compose.test.yaml', ...args);
const go = (script) => toolbox('run', '--rm', '-T', 'go', 'sh', '-c', script);
const node = (...args) => sh(process.execPath, ...args);
const image = (name, ...args) => sh('docker', 'run', '--rm', '-v', `${root}:/src:ro`, '-w', '/src', name, ...args);

/** Scans exactly the files that git would publish, so .env and build output stay out. */
function scanSecrets() {
  console.log('\n$ gitleaks on the files that git would publish');
  const pipe = { cwd: root, maxBuffer: 1 << 30 };
  const files = spawnSync('git', ['ls-files', '-co', '--exclude-standard', '-z'], pipe);
  const archive = spawnSync('tar', ['--null', '-T', '-', '-cf', '-'], { ...pipe, input: files.stdout });
  if (files.status || archive.status) throw new Error(`could not collect the files: ${files.stderr}${archive.stderr}`);
  const { status } = spawnSync('docker', ['run', '--rm', '-i', '--entrypoint', 'sh', 'ghcr.io/gitleaks/gitleaks:v8.30.1', '-c', 'mkdir /tmp/src && cd /tmp/src && tar -xf - && gitleaks dir . --redact --no-banner -v'],
    { ...pipe, input: archive.stdout, stdio: ['pipe', 'inherit', 'inherit'] });
  if (status !== 0) process.exit(1);
}

const tasks = {
  setup: ['Create .env with random secrets', () =>
    process.platform === 'win32' ? sh('powershell', '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', 'scripts/setup.ps1') : sh('sh', 'scripts/setup.sh')],
  up: ['Build and start the stack', () => compose('up', '-d', '--build', '--wait', ...extra)],
  observe: ['Start the stack with Prometheus, Tempo and Grafana', () => compose('-f', 'compose.yaml', '-f', 'compose.observability.yaml', 'up', '-d', '--build', '--wait', ...extra)],
  down: ['Stop the stack and keep its data', () => compose('-f', 'compose.yaml', '-f', 'compose.observability.yaml', 'down', ...extra)],
  logs: ['Follow the logs', () => compose('logs', '-f', '--tail', '100', ...extra)],
  lint: ['Check Go, OpenAPI and web sources', () => {
    toolbox('run', '--rm', '-T', 'lint');
    image('redocly/cli:2.97.0', 'lint', 'openapi/eventforge.yaml');
    sh('docker', 'build', '--target', 'check', '--output', 'type=cacheonly', '--build-context', 'openapi=openapi', '-f', 'deploy/docker/Dockerfile.web', 'web');
  }],
  test: ['Run the unit tests with the race detector', () => go('go vet -tags integration ./... && go test -race -count=1 ./...')],
  'test-integration': ['Run the tests that use PostgreSQL and NATS', () => {
    toolbox('up', '-d', '--wait', 'postgres', 'nats');
    go('go test -race -tags integration -count=1 -coverpkg=./internal/... -coverprofile=/tmp/cover ./... && go tool cover -func=/tmp/cover | tail -1');
  }],
  'test-e2e': ['Run the browser tests on a disposable stack', () => node('test/e2e/run.mjs', ...extra)],
  'test-observability': ['Check that metrics, traces, alerts and the dashboard work', () => node('--test', 'test/observability/observability.test.mjs')],
  chaos: ['Break a disposable stack on purpose', () => node('--test', 'test/chaos/chaos.test.mjs')],
  secrets: ['Look for credentials in the files that git would publish', scanSecrets],
  security: ['Scan dependencies, secrets and images', () => {
    go('GOFLAGS= go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...');
    scanSecrets();
    for (const name of ['app', 'web', 'receiver'])
      sh('docker', 'run', '--rm', '-v', '/var/run/docker.sock:/var/run/docker.sock', '-v', 'eventforge-trivy:/root/.cache', 'aquasec/trivy:0.77.0', 'image', '--quiet', '--exit-code', '1', '--ignore-unfixed', '--severity', 'HIGH,CRITICAL', `eventforge/${name}:local`);
  }],
  verify: ['Everything a release needs, in order', () => {
    for (const name of ['lint', 'test', 'test-integration', 'test-e2e', 'test-observability', 'chaos', 'security']) run(name);
  }],
  demo: ['Narrated tour on a disposable stack', () => node('scripts/demo.mjs', ...extra)],
  bench: ['Load test on a disposable stack', () => node('benchmark/run.mjs', ...extra)],
};

function run(name) {
  console.log(`\n### ${name}`);
  tasks[name][1]();
}

const name = process.argv[2];
if (!tasks[name]) {
  console.log('usage: node scripts/dev.mjs <task> [arguments]\n');
  for (const [k, [about]] of Object.entries(tasks)) console.log(`  ${k.padEnd(17)} ${about}`);
  process.exit(name ? 2 : 0);
}
run(name);
