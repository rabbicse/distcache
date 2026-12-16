// k6 load test for the fullstack leaderboard + chat demo (standard k6
// modules only, no extensions). It drives either app:
//
//   APP=json  backend-go, the JSON API the React app uses (/api/...)
//   APP=htmx  go-htmx, the HTML app (form posts, HTML fragments)
//
// Each "player" VU logs in once under its own name, then loops: read the
// leaderboard, submit a score, read the chat history, post a chat line,
// and now and then read the status line. "viewer" VUs (VIEWERS > 0) only
// read the leaderboard and the history, without logging in, which is most of
// the traffic of a real leaderboard.
//
// Sessions. k6 empties every VU's cookie jar before each iteration, but a
// player logs in only once, so the script keeps the sid itself and puts it
// back into the jar at the start of every iteration (useSession), as a
// browser keeps its cookie between clicks. Without that, every request after
// a VU's first iteration goes out without a session: score and chat posts get
// 401 and the board has no row for the player.
//
// Failures. The first time a VU sees a failed check for a given action and
// status, it logs the status, the failed checks and the first 200 bytes of
// the body (console.warn), so the cause shows in the run's log.
//
//   k6 run -e BASE_URL=http://localhost:8081 -e APP=json leaderboard.js
//   k6 run -e BASE_URL=http://localhost:8082 -e APP=htmx -e VUS=100 -e STEADY=5m leaderboard.js
//
// scripts/k6-showcase.sh runs it in Docker against DistCache or Redis.
//
// Rate limits. The apps allow 5 score submits and 5 chat lines per 10 s per
// session, 20 of each per 10 s per client IP, and 20 logins per minute per
// client IP (Store.Allow; the limits are fixed in NewStore). A player VU
// writes at most once every WRITE_GAP_MS (default 2200 ms) per action, so it
// stays under the session limit. The per-IP limits are the problem: from one
// load generator every VU is the same IP. Two ways to run:
//
//   SPOOF_IP=1  every VU sends X-Forwarded-For with its own address
//               (10.x.y.z). The app honours it only with TRUST_PROXY=1, as
//               behind a reverse proxy; scripts/k6-showcase.sh starts the
//               apps that way. Each simulated player then has its own IP and
//               the limits stay fully on. A 429 is then unexpected and the
//               rate_limited threshold (< 1%) fails the run.
//   SPOOF_IP=0  (default) for an app without TRUST_PROXY, such as the plain
//               docker compose stack. All VUs share the per-IP counters, so
//               most writes and logins get 429. That is the app working as
//               designed: 429 is not counted as a failed request, it is
//               counted in rate_limited and reported, and the VU waits for
//               Retry-After before trying that action again.
//
// Environment (all optional):
//   BASE_URL      app address (default http://localhost:8081, or :8082 for htmx)
//   APP           json or htmx (default json)
//   VUS           player VUs at the steady stage (default 50)
//   VIEWERS       read-only VUs at the steady stage (default 0)
//   RAMP_UP       ramp-up time (default 30s)
//   STEADY        steady time (default 2m)
//   RAMP_DOWN     ramp-down time (default 20s)
//   THINK_MIN_MS, THINK_MAX_MS  pause between a player's iterations (default 500, 1500)
//   VIEWER_THINK_MS             pause between a viewer's iterations (default 250)
//   WRITE_GAP_MS  least time between two score submits (and two chat lines) of one player (default 2200)
//   SPOOF_IP      1 to send a per-VU X-Forwarded-For (see above; default 0)
//   P95_MS        p95 latency threshold per action, in ms (default 250)
//   NAME_TAG      part of every player name, to tell runs apart (default random)

import http from "k6/http";
import { check, sleep } from "k6";
import { Counter, Rate, Trend } from "k6/metrics";
import exec from "k6/execution";

const APP = (__ENV.APP || "json").toLowerCase();
if (APP !== "json" && APP !== "htmx") {
  throw new Error(`APP must be json or htmx, not ${APP}`);
}
const BASE = (__ENV.BASE_URL || (APP === "json" ? "http://localhost:8081" : "http://localhost:8082")).replace(/\/$/, "");
const num = (name, def) => {
  const v = __ENV[name];
  if (v === undefined || v === "") return def;
  const n = Number(v);
  if (!Number.isFinite(n) || n < 0) throw new Error(`${name} must be a non-negative number, not ${v}`);
  return n;
};
const VUS = num("VUS", 50);
const VIEWERS = num("VIEWERS", 0);
const RAMP_UP = __ENV.RAMP_UP || "30s";
const STEADY = __ENV.STEADY || "2m";
const RAMP_DOWN = __ENV.RAMP_DOWN || "20s";
const THINK_MIN_MS = num("THINK_MIN_MS", 500);
const THINK_MAX_MS = Math.max(THINK_MIN_MS, num("THINK_MAX_MS", 1500));
const VIEWER_THINK_MS = num("VIEWER_THINK_MS", 250);
const WRITE_GAP_MS = num("WRITE_GAP_MS", 2200);
const SPOOF_IP = __ENV.SPOOF_IP === "1";
const P95_MS = num("P95_MS", 250);
const NAME_TAG = (__ENV.NAME_TAG || Math.random().toString(36).slice(2, 6)).replace(/[^A-Za-z0-9_-]/g, "").slice(0, 6);

// One Trend per action (its HTTP duration), and per-action counters of
// successes and of 429 answers.
const t = {
  login: new Trend("action_login", true),
  board: new Trend("action_board", true),
  score: new Trend("action_score", true),
  chatRead: new Trend("action_chat_read", true),
  chatPost: new Trend("action_chat_post", true),
  status: new Trend("action_status", true),
};
const ok = {
  login: new Counter("ok_login"),
  board: new Counter("ok_board"),
  score: new Counter("ok_score"),
  chatRead: new Counter("ok_chat_read"),
  chatPost: new Counter("ok_chat_post"),
  status: new Counter("ok_status"),
};
const limitedCount = {
  login: new Counter("limited_login"),
  score: new Counter("limited_score"),
  chatPost: new Counter("limited_chat_post"),
};
// Share of rate-limited actions among the ones that can be limited.
const rateLimited = new Rate("rate_limited");

const stages = (target) => [
  { duration: RAMP_UP, target },
  { duration: STEADY, target },
  { duration: RAMP_DOWN, target: 0 },
];

const scenarios = {
  players: { executor: "ramping-vus", startVUs: 0, stages: stages(VUS), exec: "player", gracefulRampDown: "10s" },
};
if (VIEWERS > 0) {
  scenarios.viewers = { executor: "ramping-vus", startVUs: 0, stages: stages(VIEWERS), exec: "viewer", gracefulRampDown: "10s" };
}

const thresholds = {
  http_req_failed: ["rate<0.01"],
  http_req_duration: [`p(95)<${P95_MS}`],
  checks: ["rate>0.99"],
};
for (const name of ["action_login", "action_board", "action_score", "action_chat_read", "action_chat_post", "action_status"]) {
  thresholds[name] = [`p(95)<${P95_MS}`];
}
// The same checks bar per action, so a failing run names the action at fault
// (the overall rate can hide one action failing among many that pass).
for (const action of ["login", "board", "score", "chatRead", "chatPost", "status"]) {
  thresholds[`checks{action:${action}}`] = ["rate>0.99"];
}
// With per-VU addresses nothing should be limited; with one shared address
// 429 is expected and only reported.
if (SPOOF_IP) thresholds.rate_limited = ["rate<0.01"];

export const options = {
  scenarios,
  thresholds,
  summaryTrendStats: ["avg", "min", "med", "p(90)", "p(95)", "p(99)", "max"],
  // Names the load generator in any access log.
  userAgent: "k6-distcache-showcase",
};

// 429 is the app answering as designed, not a failure; 303 is htmx's login.
http.setResponseCallback(http.expectedStatuses({ min: 200, max: 399 }, 429));

// Routes and request bodies for each app.
const routes =
  APP === "json"
    ? {
        login: (name) => ["POST", "/api/login", JSON.stringify({ name })],
        board: "/api/leaderboard",
        score: (n) => ["POST", "/api/score", JSON.stringify({ score: n })],
        chatRead: "/api/chat",
        chatPost: (text) => ["POST", "/api/chat", JSON.stringify({ text })],
        status: "/api/status",
      }
    : {
        login: (name) => ["POST", "/login", { name }],
        board: "/leaderboard",
        score: (n) => ["POST", "/score", { score: String(n) }],
        chatRead: "/", // the page carries the newest 50 messages
        chatPost: (text) => ["POST", "/chat", { text }],
        status: "/status",
      };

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

// Per-VU state (every VU has its own copy of this module).
let me = null; // this VU's player: { name, sid, best }
let nextScoreAt = 0;
let nextChatAt = 0;
let nextLoginAt = 0;
let iter = 0;
// "action status" pairs whose failure this VU has already logged.
const loggedFailures = new Set();

// verify runs the checks for one action (tagged with it, so the summary and
// the checks{action:...} thresholds show which action fails) and logs the
// first failure of each (action, status) pair.
function verify(action, res, checks) {
  const good = check(res, checks, { action });
  if (!good) logFailure(action, res, checks);
  return good;
}

function logFailure(action, res, checks) {
  const key = `${action} ${res.status}`;
  if (loggedFailures.has(key)) return;
  loggedFailures.add(key);
  const failed = Object.keys(checks).filter((name) => {
    try {
      return !checks[name](res);
    } catch (_) {
      return true;
    }
  });
  const err = res.error ? ` error=${JSON.stringify(res.error)}` : "";
  console.warn(
    `vu=${exec.vu.idInTest} ${action}: status ${res.status}${err}, failed [${failed.join("; ")}], body: ${JSON.stringify(bodyOf(res).slice(0, 200))}`,
  );
}

// useSession puts this player's sid into the VU's cookie jar, which k6 empties
// before every iteration.
function useSession() {
  if (me) http.cookieJar().set(BASE, "sid", me.sid);
}

function vuIP() {
  const id = exec.vu.idInTest;
  return `10.${(id >> 16) & 255}.${(id >> 8) & 255}.${id & 255}`;
}

function params(action, extra) {
  const headers = {};
  if (APP === "json") headers["Content-Type"] = "application/json";
  if (SPOOF_IP) headers["X-Forwarded-For"] = vuIP();
  return Object.assign({ headers, tags: { action, app: APP } }, extra || {});
}

function send(action, method, path, body, extra) {
  const res = http.request(method, BASE + path, body === undefined ? null : body, params(action, extra));
  t[action].add(res.timings.duration);
  return res;
}

function get(action, path) {
  return send(action, "GET", path);
}

// retryAfterMs reads Retry-After (seconds), at least 1 s.
function retryAfterMs(res) {
  const s = Number(res.headers["Retry-After"]);
  return (Number.isFinite(s) && s > 0 ? s : 1) * 1000;
}

// limited records whether a limitable action was answered 429.
function limited(action, res) {
  const hit = res.status === 429;
  rateLimited.add(hit, { action });
  if (hit) limitedCount[action].add(1);
  return hit;
}

function login() {
  const name = `k6-${NAME_TAG}-${exec.vu.idInTest}`.slice(0, 20);
  const [method, path, body] = routes.login(name);
  // htmx answers 303 to /; there is no need to follow it.
  const res = send("login", method, path, body, { redirects: 0 });
  if (limited("login", res)) {
    nextLoginAt = Date.now() + retryAfterMs(res);
    return;
  }
  const sid = res.cookies.sid && res.cookies.sid[0] ? res.cookies.sid[0].value : "";
  const good = verify("login", res, {
    "login: accepted": (r) => r.status === (APP === "json" ? 200 : 303),
    "login: sets the sid cookie": () => sid !== "",
  });
  if (!good) return;
  ok.login.add(1);
  me = { name, sid, best: -1 };
  // The jar may have it already; set it explicitly so it does not depend on
  // how the jar treats a response that is not followed.
  useSession();
}

function readBoard() {
  const res = get("board", routes.board);
  let good;
  if (APP === "json") {
    good = verify("board", res, {
      "board: 200": (r) => r.status === 200,
      "board: top is a list": (r) => Array.isArray(js(r, "top")),
      // Once this player has a score, its own row must be there.
      "board: has my row": (r) => !me || me.best < 0 || js(r, "me.name") === me.name,
    });
  } else {
    good = verify("board", res, {
      "board: 200": (r) => r.status === 200,
      "board: fragment": (r) => bodyOf(r).includes("<h2>Top 10</h2>"),
      "board: has my row": (r) => !me || me.best < 0 || bodyOf(r).includes("You are #"),
    });
  }
  if (good) ok.board.add(1);
}

function readHistory() {
  const res = get("chatRead", routes.chatRead);
  const good =
    APP === "json"
      ? verify("chatRead", res, {
          "history: 200": (r) => r.status === 200,
          "history: at most 50 messages": (r) => Array.isArray(js(r)) && js(r).length <= 50,
        })
      : verify("chatRead", res, {
          "history: 200": (r) => r.status === 200,
          "history: page": (r) => bodyOf(r).includes("<html") || bodyOf(r).includes("<!doctype html>"),
        });
  if (good) ok.chatRead.add(1);
}

function submitScore() {
  const n = Math.floor(Math.random() * 1_000_001);
  const [method, path, body] = routes.score(n);
  const res = send("score", method, path, body);
  if (limited("score", res)) {
    nextScoreAt = Date.now() + retryAfterMs(res);
    return;
  }
  nextScoreAt = Date.now() + WRITE_GAP_MS;
  const good =
    APP === "json"
      ? verify("score", res, {
          "score: 200": (r) => r.status === 200,
          // ZADD GT keeps the best, so it never falls below what was sent.
          "score: best >= submitted": (r) => js(r, "best") >= n,
          "score: rank >= 1": (r) => js(r, "rank") >= 1,
        })
      : verify("score", res, {
          "score: 200": (r) => r.status === 200,
          "score: note": (r) => /Your best is \d+, rank #\d+/.test(bodyOf(r)),
        });
  if (good) {
    ok.score.add(1);
    me.best = Math.max(me.best, n);
  }
}

function postChat() {
  const text = `gg from ${me.name} #${iter}`;
  const [method, path, body] = routes.chatPost(text);
  const res = send("chatPost", method, path, body);
  if (limited("chatPost", res)) {
    nextChatAt = Date.now() + retryAfterMs(res);
    return;
  }
  nextChatAt = Date.now() + WRITE_GAP_MS;
  const good =
    APP === "json"
      ? verify("chatPost", res, {
          "chat: 200": (r) => r.status === 200,
          "chat: stored": (r) => js(r, "text") === text && typeof js(r, "id") === "string",
        })
      : verify("chatPost", res, { "chat: 200": (r) => r.status === 200 });
  if (good) ok.chatPost.add(1);
}

function readStatus() {
  const res = get("status", routes.status);
  const good = verify("status", res, {
    "status: 200": (r) => r.status === 200,
    "status: names the server": (r) => /DistCache|Redis/.test(bodyOf(r)),
  });
  if (good) ok.status.add(1);
}

function think(minMs, maxMs) {
  sleep((minMs + Math.random() * (maxMs - minMs)) / 1000);
}

// setup checks the app answers and logs which server is behind it.
export function setup() {
  const res = http.get(BASE + routes.status, { tags: { action: "setup" } });
  if (res.status !== 200) {
    throw new Error(`${BASE}${routes.status} answered ${res.status}: is the app up?`);
  }
  const server = APP === "json" ? `${res.json("server")} ${res.json("distcacheVersion") || ""} (Redis ${res.json("redisVersion")})` : res.body.replace(/<[^>]+>/g, "");
  console.log(`app=${APP} base=${BASE} spoof_ip=${SPOOF_IP} server: ${server}`);
  return { server };
}

// player is one logged-in player's loop.
export function player() {
  iter++;
  useSession(); // k6 emptied the jar before this iteration
  if (!me) {
    if (Date.now() < nextLoginAt) {
      think(THINK_MIN_MS, THINK_MAX_MS);
      return;
    }
    login();
    if (!me) {
      think(THINK_MIN_MS, THINK_MAX_MS);
      return;
    }
  }
  readBoard();
  const now = Date.now();
  if (now >= nextScoreAt) submitScore();
  readHistory();
  if (now >= nextChatAt) postChat();
  if (iter % 10 === 0) readStatus();
  think(THINK_MIN_MS, THINK_MAX_MS);
}

// viewer reads without logging in.
export function viewer() {
  readBoard();
  readHistory();
  if (VIEWER_THINK_MS > 0) sleep(VIEWER_THINK_MS / 1000);
}
