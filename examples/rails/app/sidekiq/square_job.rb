# A plain Sidekiq job. The worker stores its result in Rails.cache so a test can read it.
class SquareJob
  include Sidekiq::Job

  def perform(n)
    Rails.cache.write("ex:square:#{n}", n * n, expires_in: 300)
  end
end
