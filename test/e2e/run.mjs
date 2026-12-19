// Runs the browser tests against a disposable stack, inside a container that
// shares the dashboard's network namespace. Needs Docker and Node.js only.
//   node test/e2e/run.mjs [--screenshots] [playwright arguments]
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { randomBytes } from 'node:crypto';
import { Stack, root, spawn } from '../lib/stack.mjs';

const args = process.argv.slice(2);
const screenshots = args.includes('--screenshots');
const out = join(root, 'test', 'e2e', 'test-results');
mkdirSync(out, { recursive: true });

const stack = new Stack({
  name: 'eventforge-e2e', webPort: 4840, apiPort: 4841,
  env: {
    ALLOWED_ORIGINS: 'http://localhost:4810',
    RETRY_MIN_DELAY: '200ms', RETRY_BASE_DELAY: '400ms', RETRY_MAX_DELAY: '1s',
  },
});

function inherit(cmd, argv, env) {
  return new Promise((resolve, reject) => {
    spawn(cmd, argv, { cwd: root, stdio: 'inherit', env: { ...process.env, ...env } }).on('error', reject).on('exit', (code) => resolve(code ?? 1));
  });
}

let code = 1;
try {
  if (await inherit('docker', ['build', '-q', '-t', 'eventforge/e2e:local', 'test/e2e'])) throw new Error('could not build the browser test image');
  await stack.up(['web', 'publisher', 'scheduler', 'worker', 'receiver']);
  const owner = await stack.bootstrap();
  const viewer = { email: 'viewer@example.com', password: 'pw-' + randomBytes(12).toString('hex') };
  await stack.cli(['member', 'add', '--organization-id', owner.organizationId, '--email', viewer.email, '--role', 'viewer', '--password-stdin'], { input: viewer.password + '\n' });
  const web = (await stack.compose(['ps', '-q', 'web'])).trim();
  // Values travel through the environment, so that they stay out of the process list.
  const env = { OWNER_EMAIL: owner.email, OWNER_PASSWORD: owner.password, VIEWER_EMAIL: viewer.email, VIEWER_PASSWORD: viewer.password, SCREENSHOTS: screenshots ? '1' : '' };
  code = await inherit('docker', [
    'run', '--rm', '--ipc=host', '--network', `container:${web}`,
    ...Object.keys(env).flatMap((name) => ['-e', name]),
    '-v', `${out}:/e2e/test-results`,
    'eventforge/e2e:local', 'npx', 'playwright', 'test', ...args.filter((a) => a !== '--screenshots'),
  ], env);
  if (code) console.error(await stack.compose(['logs', '--tail', '20', 'web', 'api']));
} finally {
  if (!process.env.KEEP_STACK) await stack.destroy();
}
process.exit(code);
