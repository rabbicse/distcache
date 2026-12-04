# Always fails, so Sidekiq puts it on the retry sorted set.
class FlakyJob
  include Sidekiq::Job
  sidekiq_options retry: 5

  def perform
    raise "boom"
  end
end
