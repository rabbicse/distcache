# Getting started with Rails

This page shows how a Rails 8.1 app (Ruby 3.4) uses DistCache for `Rails.cache`,
sessions, the Rails 8 `rate_limit`, Sidekiq background jobs and Action Cable.
Rails talks to Redis through the `redis` gem, so DistCache works with the
standard Redis settings. Read the [main getting-started page](README.md) first
if you have no server running yet. For plain Ruby, see [ruby.md](ruby.md).

## 1. Prerequisites

- Ruby 3.4 and Bundler (`ruby --version`). The example project's `Gemfile`
  asks for 3.4 or newer (its README also says "3.2 or newer"; the `Gemfile` is
  the one Bundler enforces).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. What the app does

| Rails feature | Setting | Route |
|---|---|---|
| `Rails.cache` | `:redis_cache_store`, database 1 | `/cache` |
| Sessions | the `:cache_store` session store | `/visit` |
| `rate_limit` | counted in `Rails.cache` | `/limited` |
| Sidekiq jobs | database 2 | `/enqueue/:n` |
| Action Cable | `adapter: redis` in `config/cable.yml` | none (broadcasts are `PUBLISH`) |

## 3. Install the client library

```sh
gem install rails -v '~> 8.1'
rails new distcache-rails --api --skip-active-record
cd distcache-rails
bundle add redis --version '~> 5.4'
bundle add sidekiq --version '~> 8.1'
```

These match the `Gemfile` of `examples/rails`: the `redis` gem for the cache
store and Action Cable, and Sidekiq 8, which uses `redis-client`.

## 4. Connect

Set the address and password in the environment (they are read below):

```sh
export DISTCACHE_ADDR=localhost:7390
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
```

In `config/application.rb`, inside `class Application < Rails::Application`:

```ruby
# DISTCACHE_ADDR=host:port is the only setting needed to reach the server.
config.x.redis_addr = ENV.fetch("DISTCACHE_ADDR", "localhost:7390")
config.x.redis_password = ENV["DISTCACHE_PASSWORD"] # nil means no password

# Rails.cache: Redis cache store in database 1. Every key starts with "ex:rails:cache:".
config.cache_store = :redis_cache_store,
  { url: "redis://#{config.x.redis_addr}/1",
    password: config.x.redis_password,
    namespace: "ex:rails:cache" }

# Sessions are kept in the same cache (the built-in :cache_store session store).
config.session_store :cache_store, key: "_distcache_session"
config.middleware.use ActionDispatch::Cookies
config.middleware.use config.session_store, config.session_options
```

An API-only app has no session middleware, which is why the last two lines
are there.

Create `config/initializers/sidekiq.rb`. Sidekiq has no key prefix option, so
it gets its own database (2) on the server:

```ruby
require "sidekiq/api"

Sidekiq.default_configuration.redis = {
  url: "redis://#{Rails.configuration.x.redis_addr}/2",
  password: Rails.configuration.x.redis_password
}
```

Replace `config/cable.yml` so Action Cable uses DistCache:

```yaml
# Action Cable over the redis adapter: broadcasts are PUBLISH, subscriptions are SUBSCRIBE.
<% addr = ENV.fetch("DISTCACHE_ADDR", "localhost:7390") %>
development:
  adapter: redis
  url: redis://<%= addr %>/0
<% if ENV["DISTCACHE_PASSWORD"].to_s != "" %>
  password: <%= ENV["DISTCACHE_PASSWORD"] %>
<% end %>
  channel_prefix: ex:rails
```

(Use the same block under `test:` and `production:`.)

## 5. The code

`config/routes.rb`:

```ruby
Rails.application.routes.draw do
  get "up" => "rails/health#show", as: :rails_health_check

  get "cache", to: "demo#cache"
  get "visit", to: "demo#visit"
  get "enqueue/:n", to: "demo#enqueue"
  get "limited", to: "demo#limited"
end
```

`app/controllers/demo_controller.rb`:

```ruby
class DemoController < ApplicationController
  # Rails 8 rate limiting: counted in Rails.cache, so it lives in the Redis cache store.
  rate_limit to: 3, within: 1.minute, only: :limited, by: -> { request.remote_ip },
             with: -> { render json: { allowed: false }, status: :too_many_requests }

  # Rails.cache.fetch: the block runs once, then the value comes from the server for 60 seconds.
  def cache
    render json: { greeting: Rails.cache.fetch("ex:greeting", expires_in: 60) { "hello from #{Socket.gethostname}" } }
  end

  # Session counter, kept in the cache store.
  def visit
    session[:count] = session.fetch(:count, 0) + 1
    render json: { count: session[:count] }
  end

  # Enqueue a Sidekiq job; `bundle exec sidekiq` runs it.
  def enqueue
    jid = SquareJob.perform_async(params[:n].to_i)
    render json: { jid: jid }
  end

  def limited
    render json: { allowed: true }
  end
end
```

`app/sidekiq/square_job.rb` (create the folder; Rails loads `app/*` folders
automatically):

```ruby
# A plain Sidekiq job. The worker stores its result in Rails.cache so you can read it.
class SquareJob
  include Sidekiq::Job

  def perform(n)
    Rails.cache.write("ex:square:#{n}", n * n, expires_in: 300)
  end
end
```

## 6. Run it

Open three terminals in the project folder, each with the two environment
variables set.

1. Terminal 1, the web server:

   ```sh
   bin/rails server
   ```

   It prints `Listening on http://127.0.0.1:3000` (Puma prints more lines).
2. Terminal 2, the Sidekiq worker:

   ```sh
   bundle exec sidekiq -r ./config/environment.rb
   ```
3. Terminal 3:

   ```sh
   curl localhost:3000/cache
   curl localhost:3000/cache
   ```

   Both print `{"greeting":"hello from <your host name>"}`. The second comes
   from DistCache.
4. Sessions (use a cookie file):

   ```sh
   curl -c jar -b jar localhost:3000/visit
   curl -c jar -b jar localhost:3000/visit
   ```

   ```json
   {"count":1}
   {"count":2}
   ```
5. Background job:

   ```sh
   curl localhost:3000/enqueue/12
   ```

   It prints `{"jid":"<24 hex characters>"}`. A moment later the Sidekiq
   terminal shows the job finishing, and the result is in DistCache:

   ```sh
   distcache-cli -n 1 GET "ex:rails:cache:ex:square:12"
   ```

   The value is Rails's serialized `144`, so it prints binary text; the key
   exists, which is the point.
6. Rate limit. The first three calls print `{"allowed":true}`; the fourth
   gives status 429 and `{"allowed":false}`:

   ```sh
   for i in 1 2 3 4; do curl -s -w " %{http_code}\n" localhost:3000/limited; done
   ```

## 7. What each step does

1. `Rails.cache.fetch` is `GET`, then `SET` with an expiry when the key is
   missing.
2. The session is one cache key per session, with an expiry.
3. `rate_limit` increments a counter key in `Rails.cache` and answers 429 over
   the limit.
4. `perform_async` pushes JSON onto the `queue:default` list. The Sidekiq
   process fetches from the list. Delayed and retried jobs wait in the
   `schedule` and `retry` sorted sets.
5. **Pub/sub.** `ActionCable.server.broadcast` is `PUBLISH`, and each
   subscribed browser channel is a `SUBSCRIBE`.
6. **Vector search.** Rails has no vector-set API. Send the commands with
   `call` on a `Redis` client:

   ```ruby
   redis = Redis.new(url: "redis://#{Rails.configuration.x.redis_addr}/3",
                     password: Rails.configuration.x.redis_password)
   redis.call("VADD", "docs", "VALUES", "3", "0.9", "0.1", "0.0", "reset-password")
   redis.call("VADD", "docs", "VALUES", "3", "0.8", "0.3", "0.1", "forgot-login")
   redis.call("VSIM", "docs", "VALUES", "3", "0.85", "0.2", "0.0", "COUNT", "2")
   # => ["reset-password", "forgot-login"]
   ```

   See [ruby.md](ruby.md) for the full vector search steps.

## 8. Errors and connection pooling

**Errors.** The cache store catches Redis errors by default: when DistCache is
down, `Rails.cache.fetch` runs the block and logs the error, so pages still
work. Set `error_handler:` on the cache store to report them. Other code sees
`Redis::CannotConnectError`, or `Redis::CommandError` with the server's text
(`NOAUTH Authentication required.`, `WRONGPASS ...`). Sidekiq retries failed
jobs on its own and logs connection errors.

**Pooling.** The Redis cache store keeps a connection pool; set
`pool: { size: 5, timeout: 1 }` in its options if you use many threads. Sidekiq
sizes its own pool from its concurrency. Action Cable's Redis adapter uses one
connection for subscriptions and one for publishing.

## 9. The matching example project

`examples/rails` is this app with a test suite. It reads `DISTCACHE_ADDR`
and, when the server has a password, `DISTCACHE_PASSWORD`.

```sh
cd examples/rails
bundle install
bin/rails test
```

It ends with:

```text
6 runs, 32 assertions, 0 failures, 0 errors, 0 skips
```

The suite takes about 17 seconds, because it waits for Sidekiq's scheduler to
move a delayed job. To run the app by hand, use the commands in section 6.
The example's README also shows how to run the tests in Docker.
