-- Run only in the isolated upgrade fixture after the race stage, using psql -v fixture=cdc_upgrade_... .
\set ON_ERROR_STOP on
SET search_path TO :"fixture";
SELECT current_schema(), current_setting('default_toast_compression'), current_setting('block_size');
SELECT encoding, count(*), sum(octet_length(data)), sum(pg_column_size(data)), sum(pg_column_size(encoding))
FROM request_body_chunks GROUP BY encoding ORDER BY encoding;
SELECT c.relname, pg_relation_size(c.oid) main, pg_indexes_size(c.oid) indexes,
       pg_table_size(NULLIF(c.reltoastrelid,0)) toast, pg_indexes_size(NULLIF(c.reltoastrelid,0)) toast_indexes,
       pg_total_relation_size(c.oid) total
FROM pg_class c WHERE relnamespace=current_schema()::regnamespace
AND relname IN ('requests','request_executions','request_body_chunks','request_body_chunk_refs') ORDER BY relname;
SELECT project_id AS p, hash AS h FROM request_body_chunks ORDER BY id LIMIT 1 \gset
EXPLAIN (ANALYZE, BUFFERS) SELECT id, hash FROM request_body_chunks
WHERE project_id=:p AND hash=:'h' ORDER BY hash COLLATE "C" FOR UPDATE;
EXPLAIN (ANALYZE, BUFFERS) SELECT sum(length(md5(data))) FROM request_body_chunks;
EXPLAIN (ANALYZE, BUFFERS) SELECT sum(length(md5(data))) FROM request_body_chunks;
SELECT pg_total_relation_size('request_body_chunks') AS after_gc;
VACUUM (ANALYZE) request_body_chunks;
SELECT pg_total_relation_size('request_body_chunks') AS after_vacuum;
SELECT count(*) AS broken FROM request_body_chunk_refs r LEFT JOIN request_body_chunks c ON c.id=r.chunk_id
LEFT JOIN requests o ON o.id=r.request_id WHERE c.id IS NULL OR o.id IS NULL OR c.project_id<>o.project_id;
