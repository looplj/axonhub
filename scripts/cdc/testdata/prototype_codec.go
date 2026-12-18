// 职责: 为固定 ASCII 语料比较全量编码和只编码已知缺失块。
// 关联文件:
//   internal/server/biz/request_body_chunks.go
//   scripts/cdc/testdata/biz_cdc_bench_test.go
// 注意事项: 原型只识别本语料不可能包含的 Zstd 帧前缀，不能用于任意生产正文。

package biz

import (
	"bytes"
	"context"
	"fmt"

	"github.com/klauspost/compress/zstd"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/requestbodychunk"
)

var cdcBenchSupportedModes = []string{"raw", "all", "preselect"}
var cdcPrototypeMode string
var cdcPrototypeCalls, cdcPrototypeBytes int64
var cdcPrototypeEncoder, cdcPrototypeDecoder = cdcPrototypeNewCodec()

func cdcPrototypeNewCodec() (*zstd.Encoder, *zstd.Decoder) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(1)), zstd.WithEncoderConcurrency(1))
	if err != nil {
		panic(err)
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(1<<20))
	if err != nil {
		panic(err)
	}
	return encoder, decoder
}

func cdcBenchSelectMode(mode string)                 { cdcPrototypeMode = mode }
func cdcBenchEnable(_ *ChunkedRequestBody, _ string) {}
func cdcBenchEncodeCounters() (int64, int64)         { return cdcPrototypeCalls, cdcPrototypeBytes }

func cdcPrototypeLookup(ctx context.Context, client *ent.Client, project int, keys []string) (map[string]struct{}, error) {
	if cdcPrototypeMode != "preselect" {
		return nil, nil
	}
	var hashes []string
	err := client.RequestBodyChunk.Query().Where(requestbodychunk.ProjectIDEQ(project), requestbodychunk.HashIn(keys...)).
		Select(requestbodychunk.FieldHash).Scan(ctx, &hashes)
	if err != nil {
		return nil, fmt.Errorf("preselect request body chunks: %w", err)
	}
	hits := make(map[string]struct{}, len(hashes))
	for _, hash := range hashes {
		hits[hash] = struct{}{}
	}
	return hits, nil
}

func cdcPrototypeEncode(raw []byte, hit bool) []byte {
	if cdcPrototypeMode == "raw" || hit {
		return raw
	}
	cdcPrototypeCalls++
	cdcPrototypeBytes += int64(len(raw))
	encoded := cdcPrototypeEncoder.EncodeAll(raw, nil)
	if len(encoded) < len(raw) {
		return encoded
	}
	return raw
}

func cdcPrototypeDecode(data []byte) ([]byte, error) {
	if bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		return cdcPrototypeDecoder.DecodeAll(data, nil)
	}
	return data, nil
}
