import { useState, type FormEvent } from "react";
import type { Message } from "../api";

const time = (ts: number) => new Date(ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

/** Chat history comes from XREVRANGE; new lines arrive over SSE. Newest first. */
export function Chat({
  messages,
  onSend,
}: {
  messages: Message[];
  onSend: ((text: string) => Promise<void>) | null;
}) {
  const [text, setText] = useState("");
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!onSend) return;
    try {
      await onSend(text);
      setText("");
      setError("");
    } catch (err) {
      setError((err as Error).message);
    }
  }

  return (
    <section className="card chat">
      <h2>Chat</h2>
      {onSend && (
        <form className="row" onSubmit={submit}>
          <input
            aria-label="Message"
            placeholder="Say something"
            maxLength={280}
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
          <button type="submit" disabled={!text.trim()}>
            Send
          </button>
        </form>
      )}
      {error && <p className="error">{error}</p>}
      <ul className="messages">
        {messages.map((m) => (
          <li key={m.id}>
            <time>{time(m.ts)}</time> <b>{m.name}</b> {m.text}
          </li>
        ))}
      </ul>
      {messages.length === 0 && <p className="muted">No messages yet.</p>}
    </section>
  );
}
