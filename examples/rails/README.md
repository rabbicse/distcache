# Rails on DistCache

A minimal Rails 8.1 API app (Ruby 3.4) with Sidekiq 8, using DistCache for the cache, sessions, rate
limiting, background jobs and Action Cable. There is no database.

| Rails feature | Config | What the test checks |
|---|---|---|
| `Rails.cache` | `:redis_cache_store`, database 1, namespace `ex:rails:cache` | fetch/TTL, increment, `write_multi`/`read_multi`, `delete_matched` |
| Sessions | built-in `:cache_store` session store | a counter survives two requests; the session is one key |
| `rate_limit` (Rails 8) | counted in `Rails.cache` | the 4th request in a minute gets 429 |
| Sidekiq | database 2 | jobs land in the `queue:default` list and the `schedule` sorted set; a real embedded Sidekiq launcher (fetcher, processor and scheduler threads) runs a job, retries a failing one into the `retry` sorted set, and delivers a scheduled job |
| Action Cable | `adapter: redis` in `config/cable.yml` | `ActionCable.server.broadcast` reaches a subscriber through the adapter |

`DISTCACHE_ADDR=host:port` (default `localhost:7390`) is the address setting; set `DISTCACHE_PASSWORD` if the server has a password. Sidekiq has no key prefix
option, so it gets its own database (2) and the tests flush that database only.

## Run

Start a server: `make build && ./bin/distcache-server`. Then:

```sh
cd examples/rails
bundle install
bin/rails test
```

This needs Ruby 3.2 or newer (macOS ships 2.6). With Docker instead:

```sh
docker run --rm -v $PWD:/work -w /work -e DISTCACHE_ADDR=host.docker.internal:7390 ruby:3.4 \
  sh -c 'bundle install && bin/rails test'
```

A server on the host is only reachable from a container if it accepts non-loopback clients, so start it
with `--protected-mode no` for that local test only.

To run the app by hand: `bin/rails server`, `bundle exec sidekiq -r ./config/environment.rb` in another
terminal, then open `/cache`, `/visit`, `/enqueue/12`, `/limited`.

## Expected output

```
6 runs, 32 assertions, 0 failures, 0 errors, 0 skips
```

The suite takes about 17 seconds, mostly waiting for Sidekiq's scheduler to move the delayed job.

## Known gaps

None found. The suite passes against DistCache and against Redis 8.4, and a standalone
`bundle exec sidekiq` process also fetched and ran a job.
