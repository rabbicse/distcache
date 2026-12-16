require_relative "boot"

require "rails"
require "active_model/railtie"
require "action_controller/railtie"
require "action_cable/engine"
require "rails/test_unit/railtie"

Bundler.require(*Rails.groups)

module DistcacheRails
  class Application < Rails::Application
    config.load_defaults 8.1
    config.api_only = true
    config.autoload_lib(ignore: %w[tasks])

    # No credentials file in this example; production must set SECRET_KEY_BASE.
    config.secret_key_base = ENV.fetch("SECRET_KEY_BASE", "distcache-example-not-a-secret") unless Rails.env.production?

    # DISTCACHE_ADDR=host:port is the only setting needed to reach the server.
    config.x.redis_addr = ENV.fetch("DISTCACHE_ADDR", "localhost:7390")
    # DISTCACHE_PASSWORD authenticates when the server has requirepass; nil means no AUTH.
    config.x.redis_password = ENV["DISTCACHE_PASSWORD"].presence

    # Rails.cache: Redis cache store in database 1. Every key starts with "ex:rails:cache:".
    config.cache_store = :redis_cache_store,
      { url: "redis://#{config.x.redis_addr}/1", password: config.x.redis_password, namespace: "ex:rails:cache" }

    # Sessions are kept in the same cache (the built-in :cache_store session store).
    config.session_store :cache_store, key: "_distcache_session"
    config.middleware.use ActionDispatch::Cookies
    config.middleware.use config.session_store, config.session_options

    config.generators.system_tests = nil
  end
end
