// Sends unique events to one project. Started by benchmark/run.mjs.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';

const { BASE_URL, PROJECT_ID, API_KEY, MODE, RATE, VUS, DURATION, ITERATIONS, RUN_ID } = __ENV;

const scenarios = {
  // Closed loop: each user sends its next event when the last one is answered.
  closed: { executor: 'constant-vus', vus: Number(VUS || 50), duration: DURATION || '30s' },
  // Open loop: arrivals do not slow down when the server does.
  open: { executor: 'constant-arrival-rate', rate: Number(RATE || 100), timeUnit: '1s', duration: DURATION || '30s', preAllocatedVUs: 100, maxVUs: 500 },
  fixed: { executor: 'shared-iterations', vus: Number(VUS || 50), iterations: Number(ITERATIONS || 1000), maxDuration: '5m' },
};

export const options = {
  scenarios: { ingest: scenarios[MODE] },
  summaryTrendStats: ['avg', 'min', 'med', 'p(95)', 'p(99)', 'max'],
  thresholds: { checks: ['rate==1'] },
};

// About 1 KiB, in the shape of an order.
const items = Array.from({ length: 8 }, (_, i) => ({ sku: `SKU-${1000 + i}`, name: 'Synthetic benchmark item', quantity: i + 1, price: 19.9 }));

export default function () {
  const n = exec.scenario.iterationInTest;
  const res = http.post(
    `${BASE_URL}/api/v1/projects/${PROJECT_ID}/events`,
    JSON.stringify({ type: 'order.created', payload: { order_id: n, currency: 'EUR', items } }),
    { headers: { Authorization: `Bearer ${API_KEY}`, 'Content-Type': 'application/json', 'Idempotency-Key': `${RUN_ID}-${n}` } },
  );
  check(res, { 'accepted with 202': (r) => r.status === 202 });
}

export function handleSummary(data) {
  const m = data.metrics;
  const d = m.http_req_duration.values;
  return {
    stdout: JSON.stringify({
      requests: m.http_reqs.values.count,
      requests_per_second: m.http_reqs.values.rate,
      accepted: m.checks.values.passes,
      not_accepted: m.checks.values.fails,
      dropped_iterations: m.dropped_iterations ? m.dropped_iterations.values.count : 0,
      latency_ms: { avg: d.avg, p50: d.med, p95: d['p(95)'], p99: d['p(99)'], max: d.max },
    }) + '\n',
  };
}
