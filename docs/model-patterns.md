# Composite keys and Go model patterns

Cicadel records PostgreSQL schema from registered GORM models. Use Go types and explicit relations; no Python inheritance runtime is involved.

## Composite identities

Declare each key field with `gorm:"primaryKey"`. Set `autoIncrement:false` on integer parts that the application supplies. Declare composite foreign keys with matching `foreignKey:` and `references:` lists. Record changes with `makemigrations`; use `change_primary_key` for an existing table. The generated PostgreSQL migration owns the key and its constraints. GORM can query by all columns with `Where(map[string]any{"tenant": tenant, "code": code})`.

Model forms bind only allowlisted data fields. For a two-column key, `Create` takes both key parts in its trusted seed, while `Update` takes a map keyed by database column names containing every part. The route and authorization scope must agree on the identity; never bind key parts from submitted form values. Fixtures represent a composite `pk` as an ordered JSON array in GORM primary-field order, for example `[7,"invoice"]`. For natural-key dumps, implement `NaturalKeyer` with a PostgreSQL unique column set. Loading an existing composite row by natural key updates its non-key fields while retaining both primary-key parts. Inserting a new composite row from natural keys alone requires database defaults for both primary-key parts; otherwise supply an ordered `pk` fixture.

Admin change, delete and history routes and formsets currently require a single integer primary key. Their constructors reject composite-key models explicitly. Use application routes and model forms for composite identities until those UI layers gain a complete identity contract.

## Shared fields, related tables and proxy types

An exported embedded struct with `gorm:"embedded"` promotes shared fields into a concrete model. `embeddedPrefix:` changes its generated column names; an embedded field may also declare `gorm:"column:reference_code"`, yielding the prefixed `audit_reference_code` column. Record either change through migrations. Model forms use the promoted Go field name and default to the database column as their input name; admin fields use the promoted Go name as their input name. GORM GEN names an embedded field with its embedding path, for example `AuditFieldsCode`, and queries the overridden column. GORM timestamps and soft-delete fields can live in the embedded struct. Each concrete type owns its own table.

For multi-table composition, define a parent and a child with a primary key that is also a foreign key to the parent. Use an explicit `belongs to` relation, for example `ParentID int64` tagged `primaryKey` plus `Parent Parent` tagged `foreignKey:ParentID;references:ID;constraint:OnDelete:CASCADE`. Create and update both rows in `database.Atomic` or a GORM transaction. The foreign key and delete action are recorded in PostgreSQL migrations.

A proxy is a second Go type with a `TableName()` method returning the existing table and its own methods or scopes. Register exactly one type as the migration owner. The application model registry rejects two owner declarations for one table at startup and names both models; `migrations.Snapshot` also rejects duplicate ownership. A non-owning proxy can be used by an installed application without a second `Model` declaration. Query and update it through GORM scopes and methods; both types see the same rows.

## Polymorphic relations

Recorded migrations reject GORM `polymorphic` relations. A type discriminator plus an unbound object ID cannot provide a PostgreSQL foreign key to every target. Model a concrete association table with explicit foreign keys instead. This gives migration, cascade and query behavior that the database can enforce.
