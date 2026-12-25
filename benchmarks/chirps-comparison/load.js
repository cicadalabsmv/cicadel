import http from 'k6/http';
import { Counter, Trend } from 'k6/metrics';

// Chirps read-only JSON API benchmark modeled on Sam Rose's Laravel Rust benchmark:
// - 80% paginated list: GET /api/v1/chirps/?page=<1..10>&size=20&order=-id (or cursor mode)
// - 20% single detail:  GET /api/v1/chirps/<1..200>/
// - Ramping arrival rate past saturation with per-10s-window zero-error peak RPS & latency tracking.

const BASE_URL = __ENV.BASE_URL || 'http://127.0.0.1:8080';
const MODE = __ENV.MODE || 'ramp'; // 'ramp' or 'sustained'
const PAGINATION = __ENV.PAGINATION || 'offset'; // 'offset' or 'cursor'
const TRAILING_SLASH =
  __ENV.TRAILING_SLASH === undefined
    ? true
    : !['0', 'false', 'no', 'off'].includes(String(__ENV.TRAILING_SLASH).toLowerCase());
const SLASH = TRAILING_SLASH ? '/' : '';
const START_RATE = parseInt(__ENV.START_RATE || '200', 10);
const MAX_RATE = parseInt(__ENV.MAX_RATE || '5000', 10);
const RAMP_SECONDS = parseInt(__ENV.RAMP_SECONDS || '120', 10);
const SUSTAINED_RATE = parseInt(__ENV.SUSTAINED_RATE || '1500', 10);
const SUSTAINED_SECONDS = parseInt(__ENV.SUSTAINED_SECONDS || '30', 10);
const PREALLOC_VUS = parseInt(__ENV.PREALLOC_VUS || '100', 10);
const MAX_VUS = parseInt(__ENV.MAX_VUS || '600', 10);

const WINDOW_SEC = 10;
const TOTAL_SECONDS = MODE === 'sustained' ? SUSTAINED_SECONDS : RAMP_SECONDS;
const NUM_WINDOWS = Math.ceil(TOTAL_SECONDS / WINDOW_SEC);

const winDur = [];
const winReqs = [];
const winErrs = [];
for (let i = 0; i < NUM_WINDOWS; i++) {
  winDur.push(new Trend(`win_${i}_dur`, true));
  winReqs.push(new Counter(`win_${i}_reqs`));
  winErrs.push(new Counter(`win_${i}_errs`));
}

export const options = {
  maxRedirects: 0,
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  summaryTimeUnit: 'ms',
  scenarios:
    MODE === 'sustained'
      ? {
          sustained: {
            executor: 'constant-arrival-rate',
            rate: SUSTAINED_RATE,
            timeUnit: '1s',
            duration: `${SUSTAINED_SECONDS}s`,
            preAllocatedVUs: PREALLOC_VUS,
            maxVUs: MAX_VUS,
          },
        }
      : {
          ramp: {
            executor: 'ramping-arrival-rate',
            startRate: START_RATE,
            timeUnit: '1s',
            preAllocatedVUs: PREALLOC_VUS,
            maxVUs: MAX_VUS,
            stages: [{ target: MAX_RATE, duration: `${RAMP_SECONDS}s` }],
          },
        },
};

export function setup() {
  const headers = { Accept: 'application/json' };
  const probeParams = { headers, redirects: 0 };

  // Warm up connection pool and verify endpoints return HTTP 200 with zero redirects.
  const listUrl = `${BASE_URL}/api/v1/chirps${SLASH}?page=1&size=20&order=-id`;
  const listRes = http.get(listUrl, probeParams);
  if (listRes.status !== 200) {
    throw new Error(
      `warmup list failed (url=${listUrl}, maxRedirects=0): status=${listRes.status} location=${listRes.headers.Location || ''} body=${listRes.body}`
    );
  }
  const listBody = listRes.json();
  if (!listBody || !Array.isArray(listBody.results) || listBody.results.length !== 20) {
    throw new Error(`unexpected list payload: count=${listBody && listBody.results ? listBody.results.length : 'nil'}`);
  }
  if (!listBody.results[0].author || !listBody.results[0].author.username) {
    throw new Error(`missing nested author in list payload: ${JSON.stringify(listBody.results[0])}`);
  }

  const detailUrl = `${BASE_URL}/api/v1/chirps/1${SLASH}`;
  const detailRes = http.get(detailUrl, probeParams);
  if (detailRes.status !== 200) {
    throw new Error(
      `warmup detail failed (url=${detailUrl}, maxRedirects=0): status=${detailRes.status} location=${detailRes.headers.Location || ''} body=${detailRes.body}`
    );
  }
  const detailBody = detailRes.json();
  if (!detailBody || detailBody.id !== 1 || !detailBody.author || !detailBody.author.username) {
    throw new Error(`unexpected detail payload: ${detailRes.body}`);
  }

  // Pre-collect all 10 cursor URLs when testing cursor pagination.
  const cursorUrls = [`${BASE_URL}/api/v1/chirps${SLASH}?cursor=&size=20`];
  if (PAGINATION === 'cursor') {
    let cur = '';
    for (let p = 0; p < 9; p++) {
      const cUrl = `${BASE_URL}/api/v1/chirps${SLASH}?cursor=${encodeURIComponent(cur)}&size=20`;
      const r = http.get(cUrl, probeParams);
      if (r.status !== 200) {
        throw new Error(`cursor warmup page ${p + 1} failed (url=${cUrl}, maxRedirects=0): status=${r.status}`);
      }
      const b = r.json();
      if (!b.next_cursor) {
        break;
      }
      cur = b.next_cursor;
      cursorUrls.push(`${BASE_URL}/api/v1/chirps${SLASH}?cursor=${encodeURIComponent(cur)}&size=20`);
    }
  }

  // Brief warmup burst (200 requests) so JIT/pools/prepared caches are warm before window 0 starts.
  for (let i = 0; i < 200; i++) {
    const r = http.get(`${BASE_URL}/api/v1/chirps/${(i % 200) + 1}${SLASH}`, {
      headers,
      responseType: 'none',
      redirects: 0,
    });
    if (r.status !== 200) {
      throw new Error(`warmup burst failed at i=${i}: status=${r.status}`);
    }
  }

  return {
    startMs: Date.now(),
    cursorUrls,
  };
}

const reqParams = {
  headers: { Accept: 'application/json' },
  responseType: 'none',
  timeout: '5s',
  redirects: 0,
};

export default function (data) {
  let url;
  if (Math.random() < 0.8) {
    if (PAGINATION === 'cursor') {
      const idx = Math.floor(Math.random() * data.cursorUrls.length);
      url = data.cursorUrls[idx];
    } else {
      const page = Math.floor(Math.random() * 10) + 1;
      url = `${BASE_URL}/api/v1/chirps${SLASH}?page=${page}&size=20&order=-id`;
    }
  } else {
    const id = Math.floor(Math.random() * 200) + 1;
    url = `${BASE_URL}/api/v1/chirps/${id}${SLASH}`;
  }

  const res = http.get(url, reqParams);
  const elapsed = Date.now() - data.startMs;
  const w = Math.min(NUM_WINDOWS - 1, Math.max(0, Math.floor(elapsed / (WINDOW_SEC * 1000))));
  winReqs[w].add(1);
  if (res.status !== 200) {
    winErrs[w].add(1);
  }
  winDur[w].add(res.timings.duration);
}

export function handleSummary(data) {
  const lines = [];
  lines.push('');
  lines.push(`=== Chirps Benchmark Summary (mode=${MODE}, pagination=${PAGINATION}, trailing_slash=${TRAILING_SLASH ? 1 : 0}) ===`);
  lines.push('Window |   RPS  | Errors |  p50 ms |  p95 ms |  p99 ms |  max ms');
  lines.push('-------+--------+--------+---------+---------+---------+--------');

  let bestWindow = null;
  let totalReqs = 0;
  let totalErrs = 0;

  for (let i = 0; i < NUM_WINDOWS; i++) {
    const reqM = data.metrics[`win_${i}_reqs`];
    const errM = data.metrics[`win_${i}_errs`];
    const durM = data.metrics[`win_${i}_dur`];
    const count = reqM ? reqM.values.count : 0;
    const errs = errM ? errM.values.count : 0;
    const rps = count / WINDOW_SEC;
    totalReqs += count;
    totalErrs += errs;

    const p50 = durM && durM.values.med !== undefined ? durM.values.med : 0;
    const p95 = durM && durM.values['p(95)'] !== undefined ? durM.values['p(95)'] : 0;
    const p99 = durM && durM.values['p(99)'] !== undefined ? durM.values['p(99)'] : 0;
    const mx = durM && durM.values.max !== undefined ? durM.values.max : 0;

    lines.push(
      `${String(i * WINDOW_SEC).padStart(3)}-${String((i + 1) * WINDOW_SEC).padStart(3)}s | ${rps.toFixed(1).padStart(6)} | ${String(errs).padStart(6)} | ${p50.toFixed(2).padStart(7)} | ${p95.toFixed(2).padStart(7)} | ${p99.toFixed(2).padStart(7)} | ${mx.toFixed(2).padStart(6)}`
    );

    if (errs === 0 && count > 0) {
      if (!bestWindow || rps > bestWindow.rps) {
        bestWindow = { idx: i, rps, p50, p95, p99, max: mx, count };
      }
    }
  }

  const dropped = data.metrics.dropped_iterations ? data.metrics.dropped_iterations.values.count : 0;
  const httpReqs = data.metrics.http_reqs ? data.metrics.http_reqs.values.count : 0;
  const httpFailed = data.metrics.http_req_failed ? data.metrics.http_req_failed.values.passes : 0;
  const allDur = data.metrics.http_req_duration ? data.metrics.http_req_duration.values : {};

  lines.push('');
  if (bestWindow) {
    lines.push(
      `PEAK_ZERO_ERR_10S: window=${bestWindow.idx * WINDOW_SEC}-${(bestWindow.idx + 1) * WINDOW_SEC}s rps=${bestWindow.rps.toFixed(1)} p50=${bestWindow.p50.toFixed(2)}ms p95=${bestWindow.p95.toFixed(2)}ms p99=${bestWindow.p99.toFixed(2)}ms max=${bestWindow.max.toFixed(2)}ms`
    );
  } else {
    lines.push('PEAK_ZERO_ERR_10S: none (all windows had errors)');
  }
  lines.push(
    `OVERALL: reqs=${totalReqs} (http_reqs=${httpReqs}) errs=${totalErrs} (http_failed=${httpFailed}) dropped_iters=${dropped} p50=${(allDur.med || 0).toFixed(2)}ms p95=${(allDur['p(95)'] || 0).toFixed(2)}ms p99=${(allDur['p(99)'] || 0).toFixed(2)}ms`
  );
  lines.push('');

  return {
    stdout: lines.join('\n'),
  };
}
