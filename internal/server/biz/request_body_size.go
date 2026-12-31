// 职责: 按需批量计算请求日志展示所需的请求体总字节数。
// 关联文件:
//   internal/server/biz/request.go
//   internal/server/biz/request_body_chunks.go
//   internal/server/biz/data_storage.go
//   internal/server/gql/axonhub.graphql
// 遵循的 Rules:
//   .agents/rules/go-general.md
//   .agents/rules/biz-services.md
// 注意事项:
//   列表路径不得读取完整的大请求体或 chunk 数据；内联正文只通过 SQL 字节长度计算，
//   chunk 正文只读取小型 manifest，外置正文只做元数据 stat。

package biz

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
)

const requestBodyEmptyProbeMaxBytes = 16

// RequestBodySize is the GraphQL-friendly per-request body size entry.
type RequestBodySize struct {
	RequestID       objects.GUID `json:"requestID"`
	RequestBodySize *int         `json:"requestBodySize"`
}

type requestBodySizeMetadataRow struct {
	ID                 int           `json:"id"`
	ProjectID          int           `json:"project_id"`
	RequestBodyChunked bool          `json:"request_body_chunked"`
	DataStorageID      sql.NullInt64 `json:"data_storage_id"`
	BodySize           sql.NullInt64 `json:"body_size"`
}

// LoadRequestBodySizes returns stored body sizes for the authorized requests
// in ids. Missing, empty, or otherwise unavailable bodies are omitted.
func (s *RequestService) LoadRequestBodySizes(ctx context.Context, ids []int) (map[int]int, error) {
	normalized := uniquePositiveRequestIDs(ids)
	sizes := make(map[int]int, len(normalized))
	if len(normalized) == 0 {
		return sizes, nil
	}

	client := s.entFromContext(ctx)
	var rows []requestBodySizeMetadataRow
	if err := client.Request.Query().
		Where(request.IDIn(normalized...)).
		Modify(func(selector *entsql.Selector) {
			selector.Select(
				entsql.As(selector.C(request.FieldID), "id"),
				entsql.As(selector.C(request.FieldProjectID), "project_id"),
				entsql.As(selector.C(request.FieldRequestBodyChunked), "request_body_chunked"),
				entsql.As(selector.C(request.FieldDataStorageID), "data_storage_id"),
				entsql.As(requestBodyByteLengthExpression(selector), "body_size"),
			)
		}).
		Scan(ctx, &rows); err != nil {
		return nil, fmt.Errorf("load request body size metadata: %w", err)
	}

	var (
		storageCache     = make(map[int]*ent.DataStorage)
		storageLoaded    = make(map[int]bool)
		chunkedIDs       []int
		probeIDs         []int
		probeSizes       = make(map[int]int64)
		externalRequests []externalRequestBodySize
	)

	for _, row := range rows {
		if row.RequestBodyChunked {
			chunkedIDs = append(chunkedIDs, row.ID)
			continue
		}

		if row.DataStorageID.Valid && row.DataStorageID.Int64 > 0 {
			storageID := int(row.DataStorageID.Int64)
			if !storageLoaded[storageID] {
				ds, err := s.getDataStorage(ctx, storageID)
				if err != nil {
					ds = nil
				}
				storageCache[storageID] = ds
				storageLoaded[storageID] = true
			}

			ds := storageCache[storageID]
			if ds == nil {
				continue
			}
			if s.shouldUseExternalStorage(ctx, ds) {
				externalRequests = append(externalRequests, externalRequestBodySize{
					requestID: row.ID,
					projectID: row.ProjectID,
					storage:   ds,
				})
				continue
			}
		}

		if !row.BodySize.Valid || row.BodySize.Int64 <= 0 {
			continue
		}
		if row.BodySize.Int64 <= requestBodyEmptyProbeMaxBytes {
			probeIDs = append(probeIDs, row.ID)
			probeSizes[row.ID] = row.BodySize.Int64
			continue
		}

		sizes[row.ID] = int(row.BodySize.Int64)
	}

	if len(probeIDs) > 0 {
		bodies, err := client.Request.Query().
			Where(request.IDIn(probeIDs...)).
			Select(request.FieldID, request.FieldRequestBody).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("load small request bodies: %w", err)
		}
		for _, bodyRow := range bodies {
			size, ok := probeSizes[bodyRow.ID]
			if !ok || requestBodyIsPlaceholder(bodyRow.RequestBody) {
				continue
			}
			sizes[bodyRow.ID] = int(size)
		}
	}

	if len(chunkedIDs) > 0 {
		manifests, err := client.Request.Query().
			Where(request.IDIn(chunkedIDs...), request.RequestBodyChunkedEQ(true)).
			Select(request.FieldID, request.FieldRequestBody).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("load request body manifests: %w", err)
		}
		for _, manifestRow := range manifests {
			size, ok := requestBodyManifestSize(manifestRow.RequestBody)
			if ok {
				sizes[manifestRow.ID] = size
			}
		}
	}

	for _, external := range externalRequests {
		size, err := s.DataStorageService.StatData(
			ctx,
			external.storage,
			GenerateRequestBodyKey(external.projectID, external.requestID),
		)
		if err != nil || size <= 0 {
			continue
		}
		sizes[external.requestID] = int(size)
	}

	return sizes, nil
}

type externalRequestBodySize struct {
	requestID int
	projectID int
	storage   *ent.DataStorage
}

func uniquePositiveRequestIDs(ids []int) []int {
	seen := make(map[int]struct{}, len(ids))
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	return result
}

func requestBodyByteLengthExpression(selector *entsql.Selector) string {
	column := selector.C(request.FieldRequestBody)
	switch selector.Dialect() {
	case dialect.Postgres:
		return fmt.Sprintf("octet_length(CAST(%s AS TEXT))", column)
	case dialect.MySQL:
		return fmt.Sprintf("LENGTH(CAST(%s AS CHAR))", column)
	default:
		return fmt.Sprintf("length(CAST(%s AS BLOB))", column)
	}
}

func requestBodyIsPlaceholder(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("null"))
}

func requestBodyManifestSize(manifest []byte) (int, bool) {
	if len(manifest) == 0 {
		return 0, false
	}

	var metadata requestBodyManifest
	if err := json.Unmarshal(manifest, &metadata); err != nil {
		return 0, false
	}
	if metadata.Version != 1 || metadata.Size <= 0 {
		return 0, false
	}

	return metadata.Size, true
}
