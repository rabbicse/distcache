require "test_helper"
require "sidekiq/embedded"
require "timeout"

# Each test drives one Rails Redis integration against the DistCache server in DISTCACHE_ADDR.
class DistCacheTest < ActionDispatch::IntegrationTest
  test "Rails.cache on the redis cache store" do
    calls = 0
    2.times { assert_equal "v", Rails.cache.fetch("ex:k", expires_in: 60) { calls += 1; "v" } }
    assert_equal 1, calls, "second read must come from the server"

    ttl = raw_redis(1).ttl("ex:rails:cache:ex:k")
    assert_operator ttl, :>, 0

    Rails.cache.write("ex:n", 1, raw: true)
    assert_equal 2, Rails.cache.increment("ex:n")
    Rails.cache.write_multi({ "ex:a" => 1, "ex:b" => 2 })
    assert_equal({ "ex:a" => 1, "ex:b" => 2 }, Rails.cache.read_multi("ex:a", "ex:b"))
    assert Rails.cache.delete("ex:a")
    assert_not Rails.cache.exist?("ex:a")
    Rails.cache.delete_matched("ex:*") # SCAN + UNLINK
    assert_nil Rails.cache.read("ex:b")
  end

  test "session store keeps the counter in Redis" do
    get "/visit"
    assert_equal 1, response.parsed_body["count"]
    get "/visit"
    assert_equal 2, response.parsed_body["count"]
    sessions = raw_redis(1).keys("ex:rails:cache:*")
    assert_equal 1, sessions.size, "the session is one key in the cache database"
  end

  test "rate_limit counts requests in the cache store" do
    3.times { get "/limited"; assert_response :success }
    get "/limited"
    assert_response :too_many_requests
  end

  test "Sidekiq pushes jobs into Redis structures" do
    SquareJob.perform_async(3)
    assert_equal 1, raw_redis(2).llen("queue:default")
    assert_equal 1, Sidekiq::Queue.new("default").size

    SquareJob.perform_in(60, 4) # scheduled jobs go to the "schedule" sorted set
    assert_equal 1, raw_redis(2).zcard("schedule")
    assert_equal 1, Sidekiq::ScheduledSet.new.size
  end

  # One embedded Sidekiq per process (Sidekiq freezes its global config), so a single test
  # covers fetch (queue), execution, retry and scheduled-job delivery.
  test "a real Sidekiq launcher runs, retries and schedules jobs" do
    SquareJob.perform_async(7)
    FlakyJob.perform_async
    SquareJob.perform_in(1, 9)
    assert_equal 2, raw_redis(2).llen("queue:default")
    assert_equal 1, raw_redis(2).zcard("schedule")

    with_sidekiq do
      # Fetch from the queue and run the job.
      eventually { Rails.cache.read("ex:square:7") == 49 }
      # The failing job is rescheduled on the retry sorted set.
      eventually { raw_redis(2).zcard("retry") == 1 }
      assert_equal 1, Sidekiq::RetrySet.new.size
      # The scheduler moves the due job from "schedule" to its queue, and it runs.
      eventually(timeout: 20) { Rails.cache.read("ex:square:9") == 81 }
    end
    assert_equal 0, raw_redis(2).llen("queue:default")
    assert_equal 0, raw_redis(2).zcard("schedule")
    assert_operator Sidekiq::Stats.new.processed, :>=, 2
  end

  test "Action Cable redis adapter delivers a broadcast" do
    received = Queue.new
    ready = Queue.new
    pubsub = ActionCable.server.pubsub
    handler = ->(message) { received << message }
    pubsub.subscribe("demo", handler, -> { ready << true })
    Timeout.timeout(10) { ready.pop }

    ActionCable.server.broadcast("demo", { text: "hello" })
    assert_equal({ "text" => "hello" }, ActiveSupport::JSON.decode(Timeout.timeout(10) { received.pop }))
    pubsub.unsubscribe("demo", handler)
  end

  private

  # Runs Sidekiq inside this process (Sidekiq's embedded mode): real fetcher, processor and
  # scheduler threads talking to the server.
  def with_sidekiq
    sidekiq = Sidekiq.configure_embed do |config|
      config.queues = %w[default]
      config.concurrency = 2
      config.average_scheduled_poll_interval = 1
      config.logger.level = Logger::WARN
    end
    sidekiq.run
    yield
  ensure
    sidekiq&.stop
  end

  def eventually(timeout: 10)
    deadline = Time.now + timeout
    sleep 0.1 until yield || Time.now > deadline
    assert yield, "condition not met within #{timeout}s"
  end
end
