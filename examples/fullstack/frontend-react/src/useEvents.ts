// useEvents subscribes to the backend's Server-Sent Events stream. The backend
// relays DistCache pub/sub messages, so every open tab sees every update.
import { useEffect, useRef, useState } from "react";
import type { LiveEvent } from "./api";

export function useEvents(onEvent: (e: LiveEvent) => void, url = "/api/events"): boolean {
  const [live, setLive] = useState(false);
  // Keep the latest callback without reopening the stream on every render.
  const handler = useRef(onEvent);
  handler.current = onEvent;

  useEffect(() => {
    const es = new EventSource(url);
    const relay = (ev: MessageEvent<string>) => handler.current(JSON.parse(ev.data) as LiveEvent);
    es.addEventListener("ready", () => setLive(true));
    es.addEventListener("score", relay);
    es.addEventListener("chat", relay);
    // EventSource reconnects by itself (the server sends retry: 3000).
    es.onerror = () => setLive(false);
    return () => es.close();
  }, [url]);

  return live;
}
