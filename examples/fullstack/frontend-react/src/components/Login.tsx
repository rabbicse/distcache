import { useState, type FormEvent } from "react";

export function Login({ onLogin }: { onLogin: (name: string) => Promise<void> }) {
  const [name, setName] = useState("");
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    try {
      await onLogin(name.trim());
    } catch (err) {
      setError((err as Error).message);
    }
  }

  return (
    <form className="card login" onSubmit={submit}>
      <h2>Pick a player name</h2>
      <p className="muted">Stored as a session hash in DistCache, with a 24 hour TTL.</p>
      <div className="row">
        <input
          aria-label="Player name"
          placeholder="e.g. ada"
          value={name}
          maxLength={20}
          onChange={(e) => setName(e.target.value)}
          autoFocus
        />
        <button type="submit" disabled={!name.trim()}>
          Play
        </button>
      </div>
      {error && <p className="error">{error}</p>}
    </form>
  );
}
