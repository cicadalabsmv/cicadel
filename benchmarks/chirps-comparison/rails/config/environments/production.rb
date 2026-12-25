require "active_support/core_ext/integer/time"

Rails.application.configure do
  config.enable_reloading = false
  config.eager_load = true
  config.consider_all_requests_local = false
  config.public_file_server.enabled = false

  config.force_ssl = false
  config.assume_ssl = false

  config.hosts = ENV.fetch("ALLOWED_HOSTS", "127.0.0.1,localhost")
                    .split(",")
                    .map(&:strip)
                    .reject(&:empty?)

  log_level = ENV.fetch("LOG_LEVEL", "fatal").strip.downcase
  if log_level == "off"
    config.logger = ActiveSupport::Logger.new(File::NULL)
    config.log_level = :fatal
  else
    config.logger = ActiveSupport::Logger.new($stderr)
    config.log_level = log_level.to_sym
  end

  config.active_support.report_deprecations = false
  config.active_record.dump_schema_after_migration = false
  config.exceptions_app = routes

  config.secret_key_base = ENV.fetch(
    "SECRET_KEY_BASE",
    "benchmark-only-not-a-secret-key-for-chirps-comparison-0123456789abcdef"
  )
end
