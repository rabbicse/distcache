require "sidekiq/api"

# Sidekiq has no key prefix option, so it gets its own database (2) on the server.
# default_configuration is shared by the client (perform_async), `bundle exec sidekiq`
# and the embedded launcher used in the tests.
Sidekiq.default_configuration.redis = { url: "redis://#{Rails.configuration.x.redis_addr}/2", password: Rails.configuration.x.redis_password }
