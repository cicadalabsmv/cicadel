# v0.5.3 recorded history

`legacy053/` was recorded, applied and verified by the released v0.5.3
`contrib/migrations` code (`Generate`, `RecordData` and a format-1 `Squash`).
Its first migration records `ON DELETE SET NULL` on the `NOT NULL` column
`legacy053_pets.owner_id`: PostgreSQL accepts the constraint and v0.5.3 applied
it. Later releases must keep loading, planning, applying and verifying it
unchanged. Do not regenerate or edit these files.
