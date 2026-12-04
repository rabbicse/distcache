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
