module Api
  module V1
    class ErrorsController < ApplicationController
      def not_found
        render json: { code: "not_found", message: "Not found" }, status: :not_found
      end
    end
  end
end
