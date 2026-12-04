import { useState, type FormEvent } from "react";

export function ScoreForm({ onSubmit }: { onSubmit: (score: number) => Promise<string> }) {
  const [score, setScore] = useState("");
  const [note, setNote] = useState<{ text: string; error: boolean } | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    try {
      setNote({ text: await onSubmit(Number(score)), error: false });
      setScore("");
    } catch (err) {
      setNote({ text: (err as Error).message, error: true });
    }
  }

  return (
    <form className="card" onSubmit={submit}>
      <h2>Submit a score</h2>
      <div className="row">
        <input
          aria-label="Score"
          type="number"
          min={0}
          max={1000000}
          required
          value={score}
          onChange={(e) => setScore(e.target.value)}
        />
        <button type="submit">Submit</button>
      </div>
      <p className="muted">Only your best score counts (ZADD GT). 5 submits per 10 seconds.</p>
      {note && <p className={note.error ? "error" : "ok"}>{note.text}</p>}
    </form>
  );
}
