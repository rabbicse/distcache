// k6 load test for distcache-gateway's JSON key-value API (standard k6
// modules only, no extensions). Every VU runs a mix of:
//
//   GET  /v1/kv/{key}            read one of KEYS seeded keys
//   PUT  /v1/kv/{key}?ttl=...    overwrite one of them (raw body, VALUE_SIZE bytes)
//   POST /v1/kv/{key}/incr       bump a per-VU counter
//   POST /v1/mget                read MGET_KEYS keys at once
//
// with a bearer token. k6 speaks HTTP/2 over TLS (it has no HTTP/3), so this
// measures the gateway's HTTP/2 path; scripts/gateway-netem.sh covers HTTP/3.
//
//   GATEWAY_TOKEN=dcg_... k6 run -e BASE_URL=https://localhost:8443 gateway.js
//
// scripts/k6-showcase.sh runs it in Docker with a throwaway token.
//
// Rate limits. The gateway gives each token a token bucket (`rate` requests
// per second, `burst`; 20 and 40 unless the token file says otherwise). A
// load test with the defaults measures the limiter, not the gateway, so the
// token for a load test needs its own `rate` and `burst` in the token file
// (scripts/k6-showcase.sh writes one with 1000000). 429 is not counted as a
// failed request: it is counted in rate_limited, the VU waits Retry-After,
// and with RATE_LIMIT_OK=0 (the default) the rate_limited threshold (< 1%)
// fails the run so a misconfigured token shows.
//
// Environment:
//   GATEWAY_TOKEN  bearer token (required); TOKENS=a,b,c spreads VUs over several
//   BASE_URL       gateway address (default https://localhost:8443)
//   INSECURE       1 (default) to accept a self-signed certificate (--dev-self-signed); 0 to verify
//   VUS            VUs at the steady stage (default 32)
//   RAMP_UP, STEADY, RAMP_DOWN   stage lengths (default 20s, 2m, 15s)
//   GET_PCT, PUT_PCT, INCR_PCT, MGET_PCT   operation mix in percent (default 70, 20, 5, 5)
//   KEYS           number of keys read and written (default 1000)
//   VALUE_SIZE     bytes per value (default 100)
//   MGET_KEYS      keys per /v1/mget (default 10; the gateway's max-mget defaults to 100)
//   TTL            seconds on every PUT (default 3600)
//   KEY_PREFIX     part of every key name, after the token's own prefix (default k6:)
//   THINK_MS       pause between a VU's requests (default 0: closed loop)
//   P95_MS         p95 latency threshold in ms (default 100)
//   RATE_LIMIT_OK  1 to only report 429s instead of failing on them (default 0)

import http from "k6/http";
import { check, sleep } from "k6";
import { Counter, Rate, Trend } from "k6/metrics";
import exec from "k6/execution";

const BASE = (__ENV.BASE_URL || "https://localhost:8443").replace(/\/$/, "");
const TOKENS = (__ENV.TOKENS || __ENV.GATEWAY_TOKEN || "")
  .split(",")
  .map((s) => s.trim())
  .filter((s) => s !== "");
if (TOKENS.length === 0) {
  throw new Error("set GATEWAY_TOKEN (or TOKENS=a,b,c) to a token from the gateway's token file");
}
const num = (name, def) => {
  const v = __ENV[name];
  if (v === undefined || v === "") return def;
  const n = Number(v);
  if (!Number.isFinite(n) || n < 0) throw new Error(`${name} must be a non-negative number, not ${v}`);
  return n;
};
const VUS = num("VUS", 32);
const GET_PCT = num("GET_PCT", 70);
const PUT_PCT = num("PUT_PCT", 20);
const INCR_PCT = num("INCR_PCT", 5);
const MGET_PCT = num("MGET_PCT", 5);
const MIX_TOTAL = GET_PCT + PUT_PCT + INCR_PCT + MGET_PCT;
if (MIX_TOTAL <= 0) throw new Error("GET_PCT + PUT_PCT + INCR_PCT + MGET_PCT must be above 0");
const KEYS = Math.max(1, Math.floor(num("KEYS", 1000)));
const VALUE_SIZE = Math.floor(num("VALUE_SIZE", 100));
const MGET_KEYS = Math.max(1, Math.floor(num("MGET_KEYS", 10)));
const TTL = Math.floor(num("TTL", 3600));
const KEY_PREFIX = __ENV.KEY_PREFIX || "k6:";
const THINK_MS = num("THINK_MS", 0);
const P95_MS = num("P95_MS", 100);
const RATE_LIMIT_OK = __ENV.RATE_LIMIT_OK === "1";

const trends = {
  get: new Trend("gw_get", true),
  put: new Trend("gw_put", true),
  incr: new Trend("gw_incr", true),
  mget: new Trend("gw_mget", true),
};
const oks = {
  get: new Counter("ok_get"),
  put: new Counter("ok_put"),
  incr: new Counter("ok_incr"),
  mget: new Counter("ok_mget"),
};
const limitedCount = new Counter("limited_total");
const rateLimited = new Rate("rate_limited");

const thresholds = {
  http_req_failed: ["rate<0.01"],
  http_req_duration: [`p(95)<${P95_MS}`],
  checks: ["rate>0.99"],
  gw_get: [`p(95)<${P95_MS}`],
  gw_put: [`p(95)<${P95_MS}`],
  gw_incr: [`p(95)<${P95_MS}`],
  gw_mget: [`p(95)<${P95_MS}`],
};
if (!RATE_LIMIT_OK) thresholds.rate_limited = ["rate<0.01"];

export const options = {
  scenarios: {
    kv: {
      executor: "ramping-vus",
      startVUs: 0,
      stages: [
        { duration: __ENV.RAMP_UP || "20s", target: VUS },
        { duration: __ENV.STEADY || "2m", target: VUS },
        { duration: __ENV.RAMP_DOWN || "15s", target: 0 },
      ],
      gracefulRampDown: "10s",
    },
  },
  thresholds,
  // --dev-self-signed certificates cannot be verified.
  insecureSkipTLSVerify: __ENV.INSECURE !== "0",
  summaryTrendStats: ["avg", "min", "med", "p(90)", "p(95)", "p(99)", "max"],
  userAgent: "k6-distcache-showcase",
};

// 404 is a failure here (every key read was seeded); 429 is reported apart.
http.setResponseCallback(http.expectedStatuses({ min: 200, max: 299 }, 429));

const VALUE = "v".repeat(VALUE_SIZE);
const keyName = (i) => `${KEY_PREFIX}${i}`;
const kvURL = (key) => `${BASE}/v1/kv/${encodeURIComponent(key)}`;

// js and bodyOf read a response for a check without throwing when the answer
// is not JSON or has no body (a refused connection, a proxy error page).
function js(r, selector) {
  try {
    return selector === undefined ? r.json() : r.json(selector);
  } catch (_) {
    return undefined;
  }
}
function bodyOf(r) {
  return typeof r.body === "string" ? r.body : "";
}

function token() {
  // In setup() there is no VU; use the first token.
  let id = 0;
  try {
    id = exec.vu.idInTest;
  } catch (_) {
    id = 0;
  }
  return TOKENS[id % TOKENS.length];
}

function params(op, contentType) {
  const headers = { Authorization: `Bearer ${token()}` };
  if (contentType) headers["Content-Type"] = contentType;
  return { headers, tags: { op } };
}

// limited records whether the answer was 429 and waits Retry-After if so.
function limited(res) {
  const hit = res.status === 429;
  rateLimited.add(hit);
  if (hit) {
    limitedCount.add(1);
    const s = Number(res.headers["Retry-After"]);
    sleep(Number.isFinite(s) && s > 0 ? s : 1);
  }
  return hit;
}

function put(key, op) {
  return http.put(`${kvURL(key)}?ttl=${TTL}`, VALUE, params(op, "application/octet-stream"));
}

// setup checks /healthz and the token, then writes the keys the VUs read, so
// every GET finds its key (each token's keys live under its own prefix, so
// with several tokens each one is seeded).
export function setup() {
  const h = http.get(`${BASE}/healthz`, { tags: { op: "setup" } });
  if (h.status !== 200) throw new Error(`${BASE}/healthz answered ${h.status}: is the gateway up and DistCache reachable?`);
  console.log(`gateway ${BASE}: ${h.body}`);
  for (const tok of TOKENS) {
    const auth = { Authorization: `Bearer ${tok}`, "Content-Type": "application/octet-stream" };
    for (let i = 0; i < KEYS; i += 100) {
      const batch = [];
      for (let j = i; j < Math.min(i + 100, KEYS); j++) {
        batch.push({ method: "PUT", url: `${kvURL(keyName(j))}?ttl=${TTL}`, body: VALUE, params: { headers: auth, tags: { op: "setup" } } });
      }
      for (const r of http.batch(batch)) {
        if (r.status !== 200) throw new Error(`seeding answered ${r.status}: ${bodyOf(r)} (does the token have "write"?)`);
      }
    }
  }
}

function doGet() {
  const key = keyName(Math.floor(Math.random() * KEYS));
  const res = http.get(kvURL(key), params("get"));
  trends.get.add(res.timings.duration);
  if (limited(res)) return;
  const good = check(res, {
    "get: 200": (r) => r.status === 200,
    "get: value": (r) => js(r, "value") === VALUE && js(r, "encoding") === "utf8",
  });
  if (good) oks.get.add(1);
}

function doPut() {
  const res = put(keyName(Math.floor(Math.random() * KEYS)), "put");
  trends.put.add(res.timings.duration);
  if (limited(res)) return;
  const good = check(res, {
    "put: 200": (r) => r.status === 200,
    "put: stored": (r) => js(r, "stored") === true,
  });
  if (good) oks.put.add(1);
}

let counter = 0; // what this VU's counter must read, if no one else touches it

function doIncr() {
  const key = `${KEY_PREFIX}counter:${exec.vu.idInTest}`;
  const res = http.post(`${kvURL(key)}/incr`, null, params("incr"));
  trends.incr.add(res.timings.duration);
  if (limited(res)) return;
  const good = check(res, {
    "incr: 200": (r) => r.status === 200,
    // Each VU owns its counter, so it rises by one per call (from wherever an
    // earlier run with the same KEY_PREFIX left it).
    "incr: counts up": (r) => {
      const v = js(r, "value");
      const ok = counter === 0 ? v >= 1 : v === counter + 1;
      counter = v;
      return ok;
    },
  });
  if (good) oks.incr.add(1);
}

function doMget() {
  const keys = [];
  for (let i = 0; i < MGET_KEYS; i++) keys.push(keyName(Math.floor(Math.random() * KEYS)));
  const res = http.post(`${BASE}/v1/mget`, JSON.stringify({ keys }), params("mget", "application/json"));
  trends.mget.add(res.timings.duration);
  if (limited(res)) return;
  const good = check(res, {
    "mget: 200": (r) => r.status === 200,
    "mget: every key found": (r) => {
      const vals = js(r, "values");
      return Array.isArray(vals) && vals.length === keys.length && vals.every((v) => v && v.value === VALUE);
    },
  });
  if (good) oks.mget.add(1);
}

export default function () {
  const roll = Math.random() * MIX_TOTAL;
  if (roll < GET_PCT) doGet();
  else if (roll < GET_PCT + PUT_PCT) doPut();
  else if (roll < GET_PCT + PUT_PCT + INCR_PCT) doIncr();
  else doMget();
  if (THINK_MS > 0) sleep(THINK_MS / 1000);
}
