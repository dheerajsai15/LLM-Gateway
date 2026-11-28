// A load test for the gateway's chat endpoint.
//
// k6 copies the shell environment into __ENV, so load .env first:
//   set -a; source .env; set +a
//   k6 run --summary-mode=full scripts/k6/chat.js
//
// The full summary also shows http_req_waiting, the time to the first byte.
//
// Settings:
//   SCENARIO     smoke (default), real or mock. See scenarios below.
//   MODELS       comma-separated models, used in turn. Default: mock-model.
//   GATEWAY_URL  default: http://localhost:8080.
//   STREAM=false for requests that are not streamed.
//
// Never use --http-debug=full: it prints the Authorization header with the key.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';

const baseURL = __ENV.GATEWAY_URL || 'http://localhost:8080';
const key = __ENV.LOAD_TEST_KEY;
// Stop before any request. Without a key, every request gets a 401.
if (!key) {
  throw new Error('LOAD_TEST_KEY is not set');
}
// Real clients stream, so the test streams unless STREAM=false.
const stream = __ENV.STREAM !== 'false';

const models = (__ENV.MODELS || 'mock-model').split(',').map((m) => m.trim()).filter((m) => m !== '');
if (models.length === 0) {
  throw new Error('MODELS has no model names');
}

const scenarios = {
  // Proves the path. It is not load.
  smoke: {
    executor: 'shared-iterations',
    vus: 1,
    iterations: 5,
  },
  // Real providers cost money. The fixed number of iterations is the cost
  // limit, and the closed model never sends more when a provider is slow.
  real: {
    executor: 'shared-iterations',
    vus: 2,
    iterations: 20,
    maxDuration: '3m',
  },
  // An open model: new requests start at the set rate, also when the old ones
  // are not finished. At 50/s and about 1.3 s per request, about 65 VUs are
  // busy (Little's law). VUs that k6 adds during the run arrive late, and
  // requests without a free VU are dropped, so the start covers the peak.
  mock: {
    executor: 'ramping-arrival-rate',
    startRate: 5,
    timeUnit: '1s',
    preAllocatedVUs: 80,
    maxVUs: 200,
    stages: [
      { target: 50, duration: '1m' },
      { target: 50, duration: '1m' },
      { target: 0, duration: '30s' },
    ],
  },
};

// Pass or fail rules for each scenario. A failed rule makes k6 exit with 99.
const thresholds = {
  // A smoke test proves the path, so every check must pass.
  smoke: { checks: ['rate==1'] },
  mock: {
    checks: ['rate>0.99'],
    http_req_failed: ['rate<0.01'],
    // The mock waits 300 ms, so this leaves 200 ms for the gateway.
    http_req_waiting: ['p(95)<500'],
    // A dropped request means that the planned load was not sent.
    dropped_iterations: ['count==0'],
  },
  // Some 429s are expected. More than half failed means a setup mistake, so
  // stop at once. The delay keeps one early 429 from stopping the run.
  real: {
    http_req_failed: [{ threshold: 'rate<0.5', abortOnFail: true, delayAbortEval: '10s' }],
  },
};

const scenario = __ENV.SCENARIO || 'smoke';
if (!Object.keys(scenarios).includes(scenario)) {
  throw new Error(`unknown SCENARIO "${scenario}": use ${Object.keys(scenarios).join(', ')}`);
}
// The mock scenario is high load. With a mock- model, a gateway that sends it
// to a real provider gets a 404 for an unknown model, which costs nothing.
if (scenario === 'mock' && !models.every((m) => m.startsWith('mock-'))) {
  throw new Error('SCENARIO=mock accepts only models that start with mock-');
}

export const options = {
  scenarios: { [scenario]: scenarios[scenario] },
  thresholds: thresholds[scenario],
};

export default function () {
  const model = models[exec.scenario.iterationInTest % models.length];
  const res = http.post(`${baseURL}/v1/chat/completions`, JSON.stringify({
    model: model,
    messages: [{ role: 'user', content: 'Say hello in one short sentence.' }],
    // Newer OpenAI models refuse max_tokens. The Anthropic adapter reads both.
    max_completion_tokens: 50,
    stream: stream,
  }), {
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${key}` },
  });

  if (stream) {
    // k6 gives the whole SSE body at the end. [DONE] shows that the stream
    // was complete and not cut off.
    check(res, {
      'status is 200': (r) => r.status === 200,
      'stream is complete': (r) => r.status === 200 && r.body.trimEnd().endsWith('data: [DONE]'),
    });
    return;
  }
  check(res, {
    'status is 200': (r) => r.status === 200,
    // An error body has no choices, so test the status first.
    'has an answer': (r) => r.status === 200 && typeof r.json('choices.0.message.content') === 'string',
  });
}
