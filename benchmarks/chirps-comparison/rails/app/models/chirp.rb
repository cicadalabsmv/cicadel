class Chirp < ApplicationRecord
  self.table_name = "chirps"

  belongs_to :author, foreign_key: :author_id, inverse_of: :chirps
end
