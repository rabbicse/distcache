# distcache-gateway examples

Clients of the HTTP gateway ([docs/guides/09-gateway.md](../../docs/guides/09-gateway.md)),
for apps that cannot speak RESP: browsers and phones.

| Folder | Platform | HTTP stack | HTTP/3 when the gateway offers it |
|---|---|---|---|
| [browser](browser/README.md) | any modern browser | `fetch` and `EventSource` | automatic (the browser follows `Alt-Svc`) |
| [ios](ios/README.md) | iOS 16+, macOS 13+ (Swift package) | `URLSession` | automatic in `URLSession` |
| [android](android/README.md) | Android 8+ (Kotlin) | OkHttp, with Cronet underneath | through Cronet (Google Play services) |

Each one stores a value with a TTL, reads it back, increments a counter, reads
several keys at once, subscribes to a channel, publishes to it and deletes the
key. Keys and channels are relative to the token's prefix.
