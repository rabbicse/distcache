import type { Leaderboard as Board } from "../api";

/** The top 10 (ZREVRANGE WITHSCORES) plus the viewer's own rank (ZREVRANK). */
export function Leaderboard({ board, me }: { board: Board; me: string | null }) {
  return (
    <section className="card">
      <h2>Top 10</h2>
      {board.top.length === 0 ? (
        <p className="muted">No scores yet. Be the first.</p>
      ) : (
        <ol className="board">
          {board.top.map((e) => (
            <li key={e.name} className={e.name === me ? "me" : undefined}>
              <span className="rank">{e.rank}</span>
              <span className="name">{e.name}</span>
              <span className="score">{e.score.toLocaleString()}</span>
            </li>
          ))}
        </ol>
      )}
      {board.me && (
        <p className="you" data-testid="my-rank">
          You are #{board.me.rank} with {board.me.score.toLocaleString()}
        </p>
      )}
    </section>
  );
}
