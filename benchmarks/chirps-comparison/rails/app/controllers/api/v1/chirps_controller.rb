require "base64"
require "json"
require "openssl"

module Api
  module V1
    class ChirpsController < ApplicationController
      DEFAULT_PAGE_SIZE = 20
      MAX_PAGE_SIZE = 100
      MAX_PAGE_NUMBER = 1_000_000
      MAX_ID = (1 << 62)

      ALLOWED_QUERY_PARAMS = {
        "page" => true,
        "size" => true,
        "order" => true,
        "cursor" => true
      }.freeze

      ORDERING_MAP = {
        "" => { id: :asc }.freeze,
        "id" => { id: :asc }.freeze,
        "-id" => { id: :desc }.freeze,
        "created_at" => { created_at: :asc, id: :asc }.freeze,
        "-created_at" => { created_at: :desc, id: :desc }.freeze
      }.freeze

      POSITIVE_INT_RE = /\A[1-9]\d*\z/
      CURSOR_KEY = "cicadel-chirps-benchmark-cursor-key-32bytes!".b.freeze
      AUTHOR_LOAD_MODE = ENV.fetch("BENCH_AUTHOR_LOAD", "eager_load").strip.downcase.freeze

      def index
        query = request.query_parameters
        query.each do |key, value|
          if !ALLOWED_QUERY_PARAMS.key?(key) || !value.is_a?(String)
            return render_error(:bad_request, "invalid_parameters", "Invalid list parameters")
          end
        end

        has_cursor = query.key?("cursor")
        if has_cursor && (query.key?("page") || query.key?("order"))
          return render_error(:bad_request, "invalid_parameters", "Cursor cannot be combined with page or order")
        end

        size = DEFAULT_PAGE_SIZE
        if query.key?("size")
          size = parse_positive_int(query["size"], MAX_PAGE_SIZE)
          return render_error(:bad_request, "invalid_parameters", "Invalid size") if size.nil?
        end

        if has_cursor
          return render_cursor_index(query["cursor"], size)
        end

        order_raw = query["order"] || ""
        order_spec = ORDERING_MAP[order_raw]
        return render_error(:bad_request, "invalid_parameters", "Unknown ordering") if order_spec.nil?

        page = 1
        if query.key?("page")
          page = parse_positive_int(query["page"], MAX_PAGE_NUMBER)
          return render_error(:bad_request, "invalid_parameters", "Invalid page") if page.nil?
        end

        offset = (page - 1) * size
        total = Chirp.count
        chirps = if total > 0 && offset < total
                   base_scope.order(order_spec).limit(size).offset(offset).to_a
                 else
                   []
                 end

        render json: {
          results: chirps.map { |chirp| serialize_chirp(chirp) },
          page: {
            limit: size,
            offset: offset
          },
          total: total
        }, status: :ok
      end

      def show
        chirp_id = parse_positive_int(params[:id].to_s, MAX_ID)
        return render_error(:not_found, "not_found", "Not found") if chirp_id.nil?

        chirp = base_scope.find_by(id: chirp_id)
        return render_error(:not_found, "not_found", "Not found") if chirp.nil?

        render json: serialize_chirp(chirp), status: :ok
      end

      private

      def base_scope
        case AUTHOR_LOAD_MODE
        when "includes", "preload"
          Chirp.includes(:author)
        else
          Chirp.eager_load(:author)
        end
      end

      def render_cursor_index(token, size)
        scope = base_scope
        if !token.empty?
          last_id = verify_cursor(token)
          return render_error(:bad_request, "invalid_cursor", "Invalid cursor") if last_id.nil?

          scope = scope.where("chirps.id > ?", last_id)
        end

        rows = scope.order(id: :asc).limit(size + 1).to_a
        more = rows.length > size
        rows = rows.first(size) if more

        payload = {
          results: rows.map { |chirp| serialize_chirp(chirp) },
          page: {
            limit: size,
            offset: 0
          },
          total: 0
        }
        payload[:next_cursor] = sign_cursor(rows.last.id) if more && !rows.empty?

        render json: payload, status: :ok
      end

      def serialize_chirp(chirp)
        author = chirp.author
        {
          id: chirp.id,
          body: chirp.body,
          author: {
            id: author.id,
            name: author.name,
            username: author.username
          },
          created_at: chirp.created_at.utc.iso8601,
          updated_at: chirp.updated_at.utc.iso8601
        }
      end

      def render_error(status, code, message)
        render json: { code: code, message: message }, status: status
      end

      def parse_positive_int(raw, maximum)
        return nil unless POSITIVE_INT_RE.match?(raw)

        value = raw.to_i
        return nil if value < 1 || value > maximum

        value
      end

      def sign_cursor(last_id)
        raw = JSON.generate({ id: last_id.to_s })
        sig = OpenSSL::HMAC.digest("SHA256", CURSOR_KEY, raw)
        "#{Base64.urlsafe_encode64(raw, padding: false)}.#{Base64.urlsafe_encode64(sig, padding: false)}"
      end

      def verify_cursor(token)
        return nil if token.bytesize > 2048

        parts = token.split(".", -1)
        return nil unless parts.length == 2

        raw = Base64.urlsafe_decode64(parts[0])
        sig = Base64.urlsafe_decode64(parts[1])
        expected = OpenSSL::HMAC.digest("SHA256", CURSOR_KEY, raw)
        return nil unless ActiveSupport::SecurityUtils.secure_compare(sig, expected)

        payload = JSON.parse(raw)
        return nil unless payload.is_a?(Hash)

        parse_positive_int(payload["id"].to_s, MAX_ID)
      rescue ArgumentError, JSON::ParserError
        nil
      end
    end
  end
end
