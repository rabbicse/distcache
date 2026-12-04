import { useCallback, useEffect, useState } from "react";
import { api, ApiError, type Leaderboard as Board, type LiveEvent, type Message, type Status } from "./api";
import { useEvents } from "./useEvents";
import { Login } from "./components/Login";
import { Leaderboard } from "./components/Leaderboard";
import { ScoreForm } from "./components/ScoreForm";
import { Chat } from "./components/Chat";
import { StatusBar } from "./components/StatusBar";

const MAX_MESSAGES = 50;

export function App() {
  // undefined while we ask /api/me, null when logged out.
  const [user, setUser] = useState<string | null | undefined>(undefined);
  const [board, setBoard] = useState<Board>({ top: [], me: null });
  const [messages, setMessages] = useState<Message[]>([]);
  const [status, setStatus] = useState<Status | null>(null);

  const refreshBoard = useCallback(() => api.leaderboard().then(setBoard).catch(() => {}), []);

  useEffect(() => {
    api
      .me()
      .then((r) => setUser(r.name))
      .catch(() => setUser(null));
    refreshBoard();
    api.chat().then(setMessages).catch(() => {});
    const poll = () => api.status().then(setStatus).catch(() => setStatus(null));
    poll();
    const t = setInterval(poll, 5000);
    return () => clearInterval(t);
  }, [refreshBoard]);

  const live = useEvents((e: LiveEvent) => {
    if (e.type === "score") {
      // The event says who changed; the order (and our own rank) comes from the server.
      refreshBoard();
    } else {
      setMessages((ms) => (ms.some((m) => m.id === e.message.id) ? ms : [e.message, ...ms].slice(0, MAX_MESSAGES)));
    }
  });

  async function login(name: string) {
    const r = await api.login(name);
    setUser(r.name);
    refreshBoard();
  }

  async function logout() {
    await api.logout();
    setUser(null);
    refreshBoard();
  }

  async function submitScore(score: number) {
    const r = await api.submitScore(score);
    return `Your best is ${r.best.toLocaleString()}, rank #${r.rank}.`;
  }

  async function sendChat(text: string) {
    try {
      await api.sendChat(text);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) setUser(null);
      throw err;
    }
  }

  return (
    <div className="app">
      <header>
        <h1>
          <span className="brand">DistCache</span> live leaderboard
        </h1>
        {user && (
          <div className="who">
            Playing as <b>{user}</b>{" "}
            <button className="link" onClick={logout}>
              Log out
            </button>
          </div>
        )}
      </header>
      <main>
        <div className="col">
          {user === null && <Login onLogin={login} />}
          {user && <ScoreForm onSubmit={submitScore} />}
          <Leaderboard board={board} me={user ?? null} />
        </div>
        <div className="col">
          <Chat messages={messages} onSend={user ? sendChat : null} />
        </div>
      </main>
      <StatusBar status={status} live={live} />
    </div>
  );
}
