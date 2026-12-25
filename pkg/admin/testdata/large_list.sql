-- PostgreSQL 17+ (SERIALIZE TEXT), in a disposable test database:
-- psql -X "$CICADEL_TEST_DATABASE_URL" -f admin/testdata/large_list.sql
-- All tables and indexes are temporary. Roll back extension creation too.
\set ON_ERROR_STOP on
\pset format unaligned
\pset tuples_only on
BEGIN;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TEMP TABLE categories (id bigint PRIMARY KEY, name text, payload jsonb);
INSERT INTO categories
SELECT i, CASE WHEN i % 5000 = 0 THEN 'Quartz' ELSE 'Category' END || i,
       jsonb_build_object('description', repeat(md5(i::text), 256))
FROM generate_series(1,250000) i;

CREATE TEMP TABLE products (id bigint PRIMARY KEY, title text, sku text, category_id bigint, notes text);
INSERT INTO products
SELECT i, CASE WHEN i % 4000 = 0 THEN 'Quartz' ELSE 'Widget' END || i,
       'Part' || i, i * 2, repeat(md5(i::text), 8)
FROM generate_series(1,125000) i;
CREATE INDEX ON products(category_id);
CREATE TEMP TABLE tags (id bigint PRIMARY KEY, name text);
INSERT INTO tags SELECT i, CASE WHEN i % 3000 = 0 THEN 'Quartz' ELSE 'Stock' END || i
FROM generate_series(1,50000) i;
CREATE TEMP TABLE product_tags (product_id bigint, tag_id bigint, PRIMARY KEY(product_id, tag_id));
INSERT INTO product_tags SELECT i, 1 + i % 50000 FROM generate_series(1,125000) i;
CREATE INDEX ON product_tags(tag_id);
ANALYZE products;
ANALYZE categories;
ANALYZE tags;
ANALYZE product_tags;

-- Print one warm-up and five measured plans per case. Include server-side
-- conversion of wide fields, excluding client/network and transaction latency.
CREATE TEMP TABLE cases (label text, stmt text);
INSERT INTO cases VALUES
('count', 'SELECT count(*) FROM products'),
('first', 'SELECT * FROM products ORDER BY id LIMIT 100'),
('first-extra', 'SELECT * FROM products ORDER BY id LIMIT 101'),
('deep', 'SELECT * FROM products ORDER BY id LIMIT 100 OFFSET 49900'),
('deep-extra', 'SELECT * FROM products ORDER BY id LIMIT 101 OFFSET 49900'),
('wide', $$SELECT * FROM categories WHERE name ILIKE '%category%' ORDER BY id LIMIT 21$$),
('narrow', $$SELECT id,name FROM categories WHERE name ILIKE '%category%' ORDER BY id LIMIT 21$$);
CREATE TEMP VIEW plans AS
SELECT label, n, format('SELECT %L; EXPLAIN (ANALYZE, BUFFERS, SERIALIZE TEXT) %s', label, stmt) AS command
FROM cases CROSS JOIN generate_series(0,5) n;
SELECT command FROM plans ORDER BY n,label \gexec
TRUNCATE cases;

-- Build the same per-term OR group as admin/search.go. Each query returns
-- the same matches in all modes for these anchored seed terms.
CREATE TEMP VIEW searches AS
WITH predicates AS (
    SELECT mode, term, CASE WHEN mode = 'prefix'
        THEN format('lower(%%s) LIKE lower(%L) ESCAPE ''\''', term || '%')
        ELSE format('%%s ILIKE %L ESCAPE ''\''', '%' || term || '%') END AS predicate
    FROM (VALUES ('contains'), ('prefix')) m(mode)
    CROSS JOIN (VALUES ('quartz'), ('part'), ('widget')) t(term)
), branches AS (
    SELECT mode, term, replace(predicate, '%s', 'p.title') || ' OR ' || replace(predicate, '%s', 'p.sku') AS direct,
        ' OR EXISTS (SELECT 1 FROM categories c WHERE c.id=p.category_id AND ' ||
        replace(predicate, '%s', 'c.name') || ')' ||
        ' OR EXISTS (SELECT 1 FROM tags t JOIN product_tags j ON j.tag_id=t.id WHERE j.product_id=p.id AND ' ||
        replace(predicate, '%s', 't.name') || ')' AS related
    FROM predicates
)
SELECT mode, 'direct' AS shape, 'SELECT count(*) FROM products p WHERE ' || direct AS stmt
FROM branches WHERE term='quartz'
UNION ALL
SELECT mode, 'mixed-' || terms, 'SELECT count(*) FROM products p WHERE ' ||
    string_agg('(' || direct || related || ')', ' AND ' ORDER BY term DESC)
FROM branches CROSS JOIN (VALUES (1), (3)) t(terms)
WHERE terms=3 OR term='quartz' GROUP BY mode,terms;

INSERT INTO cases SELECT mode || '-' || shape, stmt FROM searches WHERE mode='contains';
SELECT command FROM plans ORDER BY n,label \gexec
TRUNCATE cases;
CREATE INDEX ON products(lower(title) text_pattern_ops);
CREATE INDEX ON products(lower(sku) text_pattern_ops);
CREATE INDEX ON categories(lower(name) text_pattern_ops);
CREATE INDEX ON tags(lower(name) text_pattern_ops);
ANALYZE products;
ANALYZE categories;
ANALYZE tags;
INSERT INTO cases SELECT mode || '-' || shape, stmt FROM searches WHERE mode='prefix';
SELECT command FROM plans ORDER BY n,label \gexec
TRUNCATE cases;
CREATE INDEX ON products USING gin(title gin_trgm_ops);
CREATE INDEX ON products USING gin(sku gin_trgm_ops);
CREATE INDEX ON categories USING gin(name gin_trgm_ops);
CREATE INDEX ON tags USING gin(name gin_trgm_ops);
INSERT INTO cases SELECT 'trgm-' || shape, stmt FROM searches WHERE mode='contains';
SELECT command FROM plans ORDER BY n,label \gexec
ROLLBACK;
