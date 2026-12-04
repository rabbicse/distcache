# frontend-react

The React UI of the [fullstack demo](../README.md): Vite, React 19 and
TypeScript, no UI framework. It calls the Go API in `../backend-go` and
listens to `/api/events` with `EventSource`.

- `src/api.ts`: typed fetch client.
- `src/useEvents.ts`: the SSE hook (a "score" event refetches the leaderboard,
  a "chat" event is prepended to the chat).
- `src/components/`: login, score form, leaderboard, chat, status footer.

## Run

Prerequisites: Node 22.12 or newer, and backend-go running on :8081.

```sh
npm install
npm run dev        # http://localhost:5173, /api is proxied to :8081
npm run build      # type-check (tsc) and build into dist/, which backend-go serves
```

## Test

```sh
npm run typecheck
npm test           # Vitest + Testing Library in jsdom
```

The tests cover the API client (JSON bodies, 204, 429 errors), the
leaderboard and chat components, and the app reacting to fake SSE events.
