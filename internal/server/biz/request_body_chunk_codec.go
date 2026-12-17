// 职责: 在 Raw 和 Zstd 存储格式之间选择并无损还原请求正文分块。
// 关联文件:
//   internal/server/biz/request_body_chunks.go
//   internal/ent/schema/request_body_chunk.go
// 注意事项: encoding 由数据库字段决定，不从数据头推断。解码窗口和输出不得超过分块大小上限。

package biz

import (
	"fmt"
	"runtime"
	"sync"

	"github.com/klauspost/compress/zstd"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const (
	requestBodyChunkEncodingRaw  int16 = 0
	requestBodyChunkEncodingZstd int16 = 1
)

// Bound the retained workspaces independently of the number of requests.
const requestBodyChunkCodecMaxConcurrency = 4

var requestBodyChunkEncoder = sync.OnceValue(func() *zstd.Encoder {
	return xerrors.NoErr2(zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(1)),
		// High-entropy Base64 often has no matches but uses only 64 symbols.
		zstd.WithAllLitEntropyCompression(true),
		zstd.WithEncoderConcurrency(min(runtime.GOMAXPROCS(0), requestBodyChunkCodecMaxConcurrency)),
		zstd.WithWindowSize(requestBodyChunkMax),
		zstd.WithSingleSegment(true),
		zstd.WithEncoderCRC(true),
		zstd.WithLowerEncoderMem(true),
	))
})

var requestBodyChunkDecoder = sync.OnceValue(func() *zstd.Decoder {
	return xerrors.NoErr2(zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(min(runtime.GOMAXPROCS(0), requestBodyChunkCodecMaxConcurrency)),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(requestBodyChunkMax),
		zstd.WithDecoderMaxMemory(requestBodyChunkMax),
		zstd.WithDecodeAllCapLimit(true),
	))
})

// encodeRequestBodyChunk receives a chunk already bounded by the CDC splitter.
func encodeRequestBodyChunk(raw []byte) (data []byte, encoding int16) {
	// A nonempty checksummed frame needs at least 6 header, 4 block, and 4 checksum bytes.
	if len(raw) <= 14 {
		return raw, requestBodyChunkEncodingRaw
	}
	data = requestBodyChunkEncoder().EncodeAll(raw, nil)
	if len(data) >= len(raw) {
		return raw, requestBodyChunkEncodingRaw
	}
	return data, requestBodyChunkEncodingZstd
}

func decodeRequestBodyChunk(data []byte, encoding int16) ([]byte, error) {
	if len(data) == 0 || len(data) > requestBodyChunkMax {
		return nil, fmt.Errorf("invalid stored request body chunk size %d", len(data))
	}

	switch encoding {
	case requestBodyChunkEncodingRaw:
		return data, nil
	case requestBodyChunkEncodingZstd:
		var header zstd.Header
		if err := header.Decode(data); err != nil {
			return nil, fmt.Errorf("read request body chunk zstd header: %w", err)
		}
		capacity := requestBodyChunkMax
		if header.HasFCS {
			if header.FrameContentSize == 0 || header.FrameContentSize > requestBodyChunkMax {
				return nil, fmt.Errorf("invalid decoded request body chunk size %d", header.FrameContentSize)
			}
			capacity = int(header.FrameContentSize)
		}
		raw, err := requestBodyChunkDecoder().DecodeAll(data, make([]byte, 0, capacity))
		if err != nil {
			return nil, fmt.Errorf("decode request body chunk zstd frame: %w", err)
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("empty decoded request body chunk")
		}
		return raw, nil
	default:
		return nil, fmt.Errorf("unknown request body chunk encoding %d", encoding)
	}
}
