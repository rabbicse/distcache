import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";

function reply(status: number, body?: unknown) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

afterEach(() => vi.unstubAllGlobals());

describe("api", () => {
  it("posts JSON and returns the decoded reply", async () => {
    const fetch = vi.fn().mockResolvedValue(reply(200, { best: 80, rank: 1 }));
    vi.stubGlobal("fetch", fetch);
    await expect(api.submitScore(80)).resolves.toEqual({ best: 80, rank: 1 });
    const [url, init] = fetch.mock.calls[0];
    expect(url).toBe("/api/score");
    expect(init.method).toBe("POST");
    expect(JSON.parse(init.body)).toEqual({ score: 80 });
  });

  it("turns error replies into ApiError with the status", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(reply(429, { error: "slow down: try again in 7s" })));
    const err = await api.sendChat("hi").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(429);
    expect(err.message).toBe("slow down: try again in 7s");
  });

  it("handles 204 No Content", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(reply(204)));
    await expect(api.logout()).resolves.toBeUndefined();
  });
});
