threads_count = ENV.fetch("RAILS_MAX_THREADS", 5).to_i
threads threads_count, threads_count

workers_count = ENV.fetch("WEB_CONCURRENCY", 0).to_i
if workers_count > 0
  workers workers_count
  preload_app!
end

host = ENV.fetch("HOST", "127.0.0.1")
port = ENV.fetch("PORT", "18085")
backlog = ENV.fetch("BACKLOG", "2048")

bind "tcp://#{host}:#{port}?backlog=#{backlog}"
environment ENV.fetch("RAILS_ENV", "production")
quiet
