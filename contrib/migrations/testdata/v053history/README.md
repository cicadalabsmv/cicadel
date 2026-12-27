# Legacy recorded history fixture

`legacy053/` is a frozen recorded migration history fixture generated, applied,
and verified by an earlier `contrib/migrations` format (`Generate`, `RecordData`,
and a format-1 `Squash`). Its first migration records `ON DELETE SET NULL` on
the `NOT NULL` column `legacy053_pets.owner_id`: PostgreSQL accepts the
constraint and the legacy history applied it. Later releases must keep loading,
planning, applying, and verifying it unchanged. Do not regenerate or edit these
files.
