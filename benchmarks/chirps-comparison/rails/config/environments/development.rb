Rails.application.configure do
  config.enable_reloading = true
  config.eager_load = false
  config.consider_all_requests_local = true
  config.logger = ActiveSupport::Logger.new($stderr)
  config.log_level = ENV.fetch("LOG_LEVEL", "info").to_sym
  config.secret_key_base = "development-only-not-a-secret-key-for-chirps-comparison-0123456789"
end
