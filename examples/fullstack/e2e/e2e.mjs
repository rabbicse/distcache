#!/usr/bin/env node
// End-to-end check for a running app (Node 18+, no dependencies).
//
//   node e2e/e2e.mjs json http://localhost:8081   # backend-go (JSON API)
//   node e2e/e2e.mjs htmx http://localhost:8082   # go-htmx (HTML fragments)
//
// It opens the SSE stream, logs in two players, submits a score for each and
// a chat message, then asserts that both kinds of update arrive on the stream,
// that the leaderboard has the higher score first, and that the rate limit
// answers 429. Prints "OK <step>" per check; exits 1 on the first failure.

const [mode, base] = [process.argv[2], (process.argv[3] ?? "").replace(/\/$/, "")];
if (!["json", "htmx"].includes(mode) || !base) {
  console.error("usage: node e2e.mjs json|htmx <base-url>");
  process.exit(2);
}

const tag = Math.random().toString(36).slice(2, 7);
const alice = `alice-${tag}`;
const bob = `bob-${tag}`;
const chatText = `hello from ${alice}`;

function fail(step, msg) {
  console.error(`FAIL ${step}: ${msg}`);
  process.exit(1);
}
const ok = (step) => console.log(`OK ${step}`);

// A tiny browser: remembers the session cookie.
function player() {
  let cookie = "";
  return {
    async req(method, path, { json, form } = {}) {
      const headers = { cookie };
      let body;
      if (json !== undefined) {
        headers["content-type"] = "application/json";
        body = JSON.stringify(json);
      } else if (form !== undefined) {
        body = new URLSearchParams(form);
      }
      const res = await fetch(base + path, { method, headers, body, redirect: "manual" });
      const sid = res.headers.getSetCookie().find((c) => c.startsWith("sid="));
      if (sid) cookie = sid.split(";")[0];
      return { status: res.status, text: await res.text() };
    },
    async login(name) {
      const r =
        mode === "json"
          ? await this.req("POST", "/api/login", { json: { name } })
          : await this.req("POST", "/login", { form: { name } });
      if (!cookie || (r.status !== 200 && r.status !== 303)) fail("login", `${name}: ${r.status}`);
    },
    score(n) {
      return mode === "json"
        ? this.req("POST", "/api/score", { json: { score: n } })
        : this.req("POST", "/score", { form: { score: String(n) } });
    },
    chat(text) {
      return mode === "json" ? this.req("POST", "/api/chat", { json: { text } }) : this.req("POST", "/chat", { form: { text } });
    },
    get cookie() {
      return cookie;
    },
  };
}

// Opens the event stream and returns waitFor(predicate) over parsed events.
async function openStream(cookie) {
  const res = await fetch(base + (mode === "json" ? "/api/events" : "/events"), { headers: { cookie } });
  if (res.status !== 200 || !res.headers.get("content-type")?.startsWith("text/event-stream")) {
    fail("sse", `status ${res.status}, content-type ${res.headers.get("content-type")}`);
  }
  const events = [];
  const waiters = [];
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  (async () => {
    for (;;) {
      const { value, done } = await reader.read().catch(() => ({ done: true }));
      if (done) return;
      buf += decoder.decode(value, { stream: true });
      let i;
      while ((i = buf.indexOf("\n\n")) >= 0) {
        const block = buf.slice(0, i);
        buf = buf.slice(i + 2);
        const ev = { name: "message", data: [] };
        for (const line of block.split("\n")) {
          if (line.startsWith("event: ")) ev.name = line.slice(7);
          else if (line.startsWith("data: ")) ev.data.push(line.slice(6));
        }
        if (block.startsWith(":")) continue; // keep-alive comment
        ev.data = ev.data.join("\n");
        events.push(ev);
        waiters.forEach((w) => w());
      }
    }
  })();
  return {
    close: () => reader.cancel(),
    // Resolves once `count` events match pred.
    waitFor(step, pred, count = 1, ms = 5000) {
      return new Promise((resolve) => {
        const check = () => {
          const hits = events.filter(pred);
          if (hits.length >= count) {
            clearTimeout(timer);
            resolve(hits[count - 1]);
          }
        };
        const timer = setTimeout(() => fail(step, `no matching event within ${ms}ms; got ${JSON.stringify(events)}`), ms);
        waiters.push(check);
        check();
      });
    },
  };
}

const names = (html) => [...html.matchAll(/<span class="name">([^<]+)<\/span>/g)].map((m) => m[1]);

const a = player();
const b = player();
await a.login(alice);
await b.login(bob);
ok("login");

// alice's stream (in htmx mode the fragments are rendered for her).
const stream = await openStream(a.cookie);
await stream.waitFor("sse ready", (e) => e.name === "ready");
ok("sse connected");

// The reply carries the player's rank ("rank": n, or "rank #n" in the fragment).
const rankOf = (r) => Number(mode === "json" ? JSON.parse(r.text).rank : /rank #(\d+)/.exec(r.text)?.[1]);
const ranks = {};
for (const [p, n, who] of [[a, 50, alice], [b, 80, bob]]) {
  const r = await p.score(n);
  if (r.status !== 200) fail("score", `${who}: ${r.status} ${r.text}`);
  ranks[who] = rankOf(r);
}
ok("scores submitted");
const c = await a.chat(chatText);
if (c.status !== 200) fail("chat", `${c.status} ${c.text}`);
ok("chat posted");

if (mode === "json") {
  await stream.waitFor("sse score", (e) => e.name === "score" && JSON.parse(e.data).name === bob);
  await stream.waitFor("sse score", (e) => e.name === "score" && JSON.parse(e.data).name === alice);
  await stream.waitFor("sse chat", (e) => e.name === "chat" && JSON.parse(e.data).message?.text === chatText);
} else {
  // One "score" event per submit, each a leaderboard fragment rendered for alice.
  const ev = await stream.waitFor("sse score", (e) => e.name === "score", 2);
  if (!/You are #\d+ with 50/.test(ev.data)) fail("sse score", ev.data);
  await stream.waitFor("sse chat", (e) => e.name === "chat" && e.data.includes(chatText));
}
ok("sse received score and chat");

if (mode === "json") {
  const lb = JSON.parse((await a.req("GET", "/api/leaderboard")).text);
  const order = lb.top.map((e) => e.name).filter((n) => n === alice || n === bob);
  if (order.length === 2 && order.join() !== [bob, alice].join()) fail("leaderboard order", JSON.stringify(lb.top));
  if (lb.me?.name !== alice || lb.me.score !== 50) fail("leaderboard me", JSON.stringify(lb.me));
} else {
  const html = (await a.req("GET", "/leaderboard")).text;
  const order = names(html).filter((n) => n === alice || n === bob);
  if (order.length === 2 && order.join() !== [bob, alice].join()) fail("leaderboard order", names(html).join());
  if (!html.includes("with 50")) fail("leaderboard me", html);
}
ok("leaderboard order");

// Others may share the leaderboard, so compare ranks rather than absolute rows:
// alice's rank now must be below bob's.
const aliceRank = mode === "json"
  ? JSON.parse((await a.req("GET", "/api/leaderboard")).text).me.rank
  : Number(/You are #(\d+)/.exec((await a.req("GET", "/leaderboard")).text)?.[1]);
if (!(ranks[bob] < aliceRank)) fail("ranks", `bob #${ranks[bob]}, alice #${aliceRank}`);
ok(`ranks (bob #${ranks[bob]}, alice #${aliceRank})`);

// Rate limit: 5 chat messages per 10 s; alice already sent one.
let limited = 0;
for (let i = 0; i < 6; i++) if ((await a.chat(`spam ${i}`)).status === 429) limited++;
if (limited === 0) fail("rate limit", "no 429 after 7 messages");
ok(`rate limit (${limited} of 6 rejected with 429)`);

stream.close();
process.exit(0);
