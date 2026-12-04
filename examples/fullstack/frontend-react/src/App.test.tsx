import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import { App } from "./App";

// A stand-in for the browser's EventSource that the test can push events into.
class FakeEventSource {
  static last: FakeEventSource;
  listeners: Record<string, ((e: MessageEvent) => void)[]> = {};
  onerror: (() => void) | null = null;
  constructor(public url: string) {
    FakeEventSource.last = this;
  }
  addEventListener(type: string, fn: (e: MessageEvent) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  close() {}
  emit(type: string, data: unknown) {
    const ev = new MessageEvent(type, { data: JSON.stringify(data) });
    this.listeners[type]?.forEach((fn) => fn(ev));
  }
}

let top = [{ rank: 1, name: "ann", score: 50 }];

beforeEach(() => {
  top = [{ rank: 1, name: "ann", score: 50 }];
  vi.stubGlobal("EventSource", FakeEventSource);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) => {
      const body: Record<string, unknown> = {
        "/api/me": { name: "ann" },
        "/api/leaderboard": { top, me: top.find((e) => e.name === "ann") ?? null },
        "/api/chat": [],
        "/api/status": { server: "DistCache", redisVersion: "8.4.0", distcacheVersion: "1.0.0", pingMs: 0.12 },
      };
      return new Response(JSON.stringify(body[url]), { status: 200 });
    }),
  );
});

afterEach(() => vi.unstubAllGlobals());

describe("App", () => {
  it("loads state, then applies live score and chat events", async () => {
    render(<App />);
    expect(await screen.findByText(/Playing as/)).toHaveTextContent("Playing as ann");
    expect(await screen.findByText(/Served from/)).toHaveTextContent("DistCache 1.0.0 (Redis 8.4.0)");
    const es = FakeEventSource.last;
    expect(es.url).toBe("/api/events");

    act(() => es.emit("ready", {}));
    expect(document.querySelector(".dot.on")).not.toBeNull();

    // A score event makes the app refetch the leaderboard.
    top = [
      { rank: 1, name: "bob", score: 80 },
      { rank: 2, name: "ann", score: 50 },
    ];
    act(() => es.emit("score", { type: "score", name: "bob", score: 80 }));
    await waitFor(() => expect(screen.getByTestId("my-rank")).toHaveTextContent("You are #2"));
    expect(document.querySelector(".board li")).toHaveTextContent("bob");

    act(() =>
      es.emit("chat", { type: "chat", message: { id: "1-0", name: "bob", text: "gg", ts: Date.now() } }),
    );
    expect(await screen.findByText("gg")).toBeInTheDocument();
  });
});
