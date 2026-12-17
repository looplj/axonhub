// 职责: 隔离 Base64 字面量熵编码与 Zstd 等级对无损存储的影响。
// 关联文件:
//   internal/server/biz/request_body_chunk_codec.go

package cdc_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestLiteralEntropy(t *testing.T) {
	r := rand.NewChaCha8([32]byte{12})
	var blocks [][]byte
	for _, size := range []int{1024, 4096, 16384, 32768, 65536} {
		for range 16 {
			buf := make([]byte, size*3/4)
			r.Read(buf)
			blocks = append(blocks, []byte(base64.StdEncoding.EncodeToString(buf)))
		}
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(65536))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	for _, level := range []int{1, 3} {
		for _, entropy := range []bool{false, true} {
			enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)), zstd.WithAllLitEntropyCompression(entropy), zstd.WithWindowSize(65536), zstd.WithLowerEncoderMem(true), zstd.WithSingleSegment(true))
			if err != nil {
				t.Fatal(err)
			}
			input, stored := 0, 0
			for _, raw := range blocks {
				data := enc.EncodeAll(raw, nil)
				out, err := dec.DecodeAll(data, nil)
				if err != nil || !bytes.Equal(raw, out) {
					t.Fatalf("round trip: %v", err)
				}
				input += len(raw)
				stored += min(len(raw), len(data))
			}
			enc.Close()
			fmt.Printf("level=%d literal=%t input=%d stored=%d\n", level, entropy, input, stored)
		}
	}
}
