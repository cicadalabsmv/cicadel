require_relative "boot"

require "rails"
# Load only the frameworks needed for a production JSON API with ActiveRecord.
require "active_model/railtie"
require "active_record/railtie"
require "action_controller/railtie"

Bundler.require(*Rails.groups)

module ChirpsRails
  class Application < Rails::Application
    config.load_defaults 8.1
    config.api_only = true

    config.time_zone = "UTC"
    config.active_record.default_timezone = :utc

    config.autoload_lib(ignore: %w[assets tasks]) if Dir.exist?(File.expand_path("../lib", __dir__))
  end
end
