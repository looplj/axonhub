# Request Body Storage Replay

[中文](../../zh/development/request-body-replay.md)

## Current method

`TestRequestBodyPayloadReplayFile` passes ordered request/execution JSON pairs through `CreateRequest` and `CreateRequestExecution`. It reports byte reuse, unique chunk payload, manifests, references, input-item changes and committed pair latency. Timing includes both commits and chunking/hashing; fixture loading, setup, metric calculations and roundtrip verification are outside it. No upstream API is called.

`TestRequestBodyPayloadReplayAppendOnly` uses deterministic growing bodies and a temporary SQLite file. Private replay is opt-in through `AXONHUB_TEST_PAYLOAD_REPLAY_FILE`; each JSONL line contains original `request_body` and `execution_body` JSON objects. Preserve captured bytes and chronological order rather than parsing and serializing them again. The test logs metrics and fixture SHA-256, not body content.

The optional PostgreSQL fixture accepts only a loopback `axonhub_payload_test` database through `AXONHUB_TEST_PAYLOAD_PG_DSN`, creating/removing a dedicated schema. Without that setting it uses temporary persistent SQLite with `synchronous=FULL`. Do not point the fixture at an application database.

## Chunk policy and measurements

The current policy separates raw input-array contents from envelope fields, retains coarse content boundaries and splits unfinished tails at item ends after the configured minimum. Chunks remain original byte slices, with a 64KiB maximum; manifest version 1 remains readable. Invalid JSON, duplicate input keys and non-array input use the whole-body CDC path.

The replay reports raw change spans separately from individual input-item and envelope-field changes. Logical new chunk bytes, stored database space and WAL/network traffic are different measurements. SQL normalization also means inline PostgreSQL bodies need JSONB equivalence checks, while chunk reconstruction is checked byte-for-byte.

## Validation limits

Replay output is a result for the chosen fixture, database and concurrency. It does not establish production latency, all-provider behavior, network cost or WAL amplification. Private fixture availability and historical measurements are not current verification results. Source and tests under `internal/server/biz/` define the current policy; this documentation update did not execute the replay.
