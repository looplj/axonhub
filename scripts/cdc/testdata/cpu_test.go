// 职责: 在固定 CDC 块上用进程 CPU 计时，分开统计编码和解码。
// 关联文件:
//   scripts/cdc/testdata/biz_cdc_bench_test.go
//   internal/server/biz/request_body_chunk_codec.go

package biz

import (
	"bytes"
	"fmt"
	"testing"
)

func TestCDCCodecCPU(t *testing.T) {
	corpus := cdcBenchCorpus(t)
	type block struct {
		data     []byte
		encoding int16
	}
	blocks := make([]block, len(corpus.chunks))
	var stored int
	for i, raw := range corpus.chunks {
		data, encoding := encodeRequestBodyChunk(raw)
		blocks[i] = block{data, encoding}
		stored += len(data)
		decoded, err := decodeRequestBodyChunk(data, encoding)
		if err != nil || !bytes.Equal(raw, decoded) {
			t.Fatalf("block %d: %v", i, err)
		}
	}
	const passes = 8
	for rep := range 5 {
		for n := range 2 {
			encode := (n+rep)%2 == 0
			total := 0
			start := cdcBenchClientCPU(t)
			for range passes {
				for i, b := range blocks {
					if encode {
						data, _ := encodeRequestBodyChunk(corpus.chunks[i])
						total += len(data)
					} else {
						raw, err := decodeRequestBodyChunk(b.data, b.encoding)
						if err != nil {
							t.Fatal(err)
						}
						total += len(raw)
					}
				}
			}
			cpu := cdcBenchClientCPU(t) - start
			want := corpus.bytes
			if encode {
				want = int64(stored)
			}
			if int64(total) != want*passes {
				t.Fatal("unexpected output byte count")
			}
			fmt.Printf("CDC_CPU encode=%v rep=%d bytes=%d stored=%d cpu_ns=%d seconds_per_gb=%.5f\n", encode, rep, corpus.bytes*passes, stored*passes, cpu.Nanoseconds(), float64(cpu.Nanoseconds())/float64(corpus.bytes*passes))
		}
	}
}
