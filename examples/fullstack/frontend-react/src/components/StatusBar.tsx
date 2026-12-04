import type { Status } from "../api";

/** "Served from DistCache": PING round trip and the version from INFO server. */
export function StatusBar({ status, live }: { status: Status | null; live: boolean }) {
  return (
    <footer className="status">
      <span className={live ? "dot on" : "dot"} title={live ? "live" : "reconnecting"} />
      {status ? (
        <span>
          Served from <b>{status.server}</b>
          {status.distcacheVersion && ` ${status.distcacheVersion}`} (Redis {status.redisVersion}) · PING{" "}
          {status.pingMs.toFixed(2)} ms
        </span>
      ) : (
        <span>Connecting…</span>
      )}
    </footer>
  );
}
