ENV["RAILS_ENV"] ||= "test"
require_relative "../config/environment"
require "rails/test_help"

# Every test starts and ends with the example's keys removed: Rails.cache keys (database 1,
# prefix ex:rails:cache:) and Sidekiq's keys (database 2, which only Sidekiq uses).
class ActiveSupport::TestCase
  def raw_redis(db = 0)
    host, port = Rails.configuration.x.redis_addr.split(":")
    Redis.new(host: host, port: port.to_i, db: db, password: Rails.configuration.x.redis_password)
  end

  def clean_keys
    cache = raw_redis(1)
    cache.scan_each(match: "ex:rails:*") { |k| cache.del(k) }
    raw_redis(2).flushdb
  end

  setup { clean_keys }
  teardown { clean_keys }
end
