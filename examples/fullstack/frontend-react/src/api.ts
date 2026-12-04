// api.ts is the typed client for the Go backend's JSON API.

export interface Entry {
  rank: number;
  name: string;
  score: number;
}

export interface Leaderboard {
  top: Entry[];
  me: Entry | null;
}

export interface Message {
  id: string;
  name: string;
  text: string;
  ts: number; // Unix milliseconds
}

export interface Status {
  server: string;
  redisVersion: string;
  distcacheVersion?: string;
  pingMs: number;
}

/** What the backend pushes over /api/events (the pub/sub payload as is). */
export type LiveEvent =
  | { type: "score"; name: string; score: number }
  | { type: "chat"; message: Message };

/** ApiError carries the HTTP status, so callers can tell 401 and 429 apart. */
export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
  ) {
    super(message);
  }
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    const err = await res.json().catch(() => ({ error: res.statusText }));
    throw new ApiError(res.status, err.error ?? res.statusText);
  }
  return res.status === 204 ? (undefined as T) : res.json();
}

export const api = {
  me: () => call<{ name: string }>("GET", "/api/me"),
  login: (name: string) => call<{ name: string }>("POST", "/api/login", { name }),
  logout: () => call<void>("POST", "/api/logout"),
  leaderboard: () => call<Leaderboard>("GET", "/api/leaderboard"),
  submitScore: (score: number) => call<{ best: number; rank: number }>("POST", "/api/score", { score }),
  chat: () => call<Message[]>("GET", "/api/chat"),
  sendChat: (text: string) => call<Message>("POST", "/api/chat", { text }),
  status: () => call<Status>("GET", "/api/status"),
};
