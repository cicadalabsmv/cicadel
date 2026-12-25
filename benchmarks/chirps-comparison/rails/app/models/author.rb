class Author < ApplicationRecord
  self.table_name = "authors"

  has_many :chirps, foreign_key: :author_id, inverse_of: :author
end
