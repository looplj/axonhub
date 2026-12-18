// 职责: 验证请求正文分块的压缩保真、解码边界和非法数据处理，并测量编解码开销。
// 关联文件:
//   internal/server/biz/request_body_chunk_codec.go
//   internal/server/biz/request_body_chunks.go

package biz

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

func TestRequestBodyChunkBase64(t *testing.T) {
	for _, size := range []int{1024, 4096, 16384, 32768, 65536} {
		raw := []byte(base64.StdEncoding.EncodeToString(requestBodyChunkTestNoise(size * 3 / 4)))
		data, encoding := encodeRequestBodyChunk(raw)
		if encoding != requestBodyChunkEncodingZstd || len(data) >= len(raw) {
			t.Fatalf("base64 chunk did not shrink: %d -> %d", size, len(data))
		}
		decoded, err := decodeRequestBodyChunk(data, encoding)
		if err != nil || !bytes.Equal(raw, decoded) {
			t.Fatalf("base64 %d: round trip mismatch: %v", size, err)
		}
	}
}

func TestRequestBodyChunkCodec(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		raw      []byte
		encoding int16
	}{
		{"one-byte tail", []byte{0xff}, requestBodyChunkEncodingRaw},
		{"raw with zstd magic", []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00}, requestBodyChunkEncodingRaw},
		{"compressed tail", bytes.Repeat([]byte("é"), 128), requestBodyChunkEncodingZstd},
		{"64 KiB compressible", bytes.Repeat([]byte{'x'}, requestBodyChunkMax), requestBodyChunkEncodingZstd},
		{"64 KiB incompressible", requestBodyChunkTestNoise(requestBodyChunkMax), requestBodyChunkEncodingRaw},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, encoding := encodeRequestBodyChunk(tc.raw)
			if encoding != tc.encoding {
				t.Fatalf("encoding = %d, want %d", encoding, tc.encoding)
			}
			if encoding == requestBodyChunkEncodingZstd && len(data) >= len(tc.raw) {
				t.Fatalf("zstd did not reduce %d bytes (stored %d)", len(tc.raw), len(data))
			}
			decoded, err := decodeRequestBodyChunk(data, encoding)
			if err != nil || !bytes.Equal(decoded, tc.raw) {
				t.Fatalf("round trip mismatch, decoded %d of %d bytes: %v", len(decoded), len(tc.raw), err)
			}
		})
	}
}

func TestDecodeRequestBodyChunkRejectsInvalidData(t *testing.T) {
	t.Parallel()

	frame, _ := encodeRequestBodyChunk(bytes.Repeat([]byte("checksum"), 1024))
	badCRC := bytes.Clone(frame)
	badCRC[len(badCRC)-1] ^= 1

	// A legal skippable frame makes the stored bytes too large without changing the output.
	largeData := make([]byte, requestBodyChunkMax+1)
	copy(largeData, []byte{0x50, 0x2a, 0x4d, 0x18})
	binary.LittleEndian.PutUint32(largeData[4:], uint32(len(largeData)-len(frame)-8))
	copy(largeData[len(largeData)-len(frame):], frame)

	// These are independent Zstd fixtures. The first byte after the magic is
	// the frame descriptor. The following value is the window descriptor for
	// multi-segment frames, or the content size for single-segment frames.
	emptyFrame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 0x00, 0x01, 0x00, 0x00}
	largeWindow := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x09, 0x00, 0x00, 'x'}
	largeContentSize := []byte{
		0x28, 0xb5, 0x2f, 0xfd, 0x60, 0x01, 0xff,
		0x02, 0x00, 0x08, 'x', 0x0b, 0x00, 0x00, 'x',
	}
	// An undeclared content size and an allowed 64 KiB window. One RLE block
	// expands to 64 KiB and a second block takes it over the output limit.
	largeOutput := []byte{
		0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x30,
		0x02, 0x00, 0x08, 'x', 0x0b, 0x00, 0x00, 'x',
	}
	maxOutput := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x30, 0x03, 0x00, 0x08, 'x'}
	decoded, err := decodeRequestBodyChunk(maxOutput, requestBodyChunkEncodingZstd)
	if err != nil || !bytes.Equal(decoded, bytes.Repeat([]byte{'x'}, requestBodyChunkMax)) {
		t.Fatalf("valid frame without content size at the output limit: bytes = %d, err = %v", len(decoded), err)
	}

	for _, tc := range []struct {
		name     string
		encoding int16
		data     []byte
	}{
		{"empty raw", requestBodyChunkEncodingRaw, nil},
		{"empty zstd", requestBodyChunkEncodingZstd, nil},
		{"oversized raw", requestBodyChunkEncodingRaw, make([]byte, requestBodyChunkMax+1)},
		{"oversized stored zstd", requestBodyChunkEncodingZstd, largeData},
		{"unknown positive encoding", 2, frame},
		{"unknown negative encoding", -1, frame},
		{"invalid magic", requestBodyChunkEncodingZstd, []byte("not a zstd frame")},
		{"truncated header", requestBodyChunkEncodingZstd, frame[:5]},
		{"truncated checksum", requestBodyChunkEncodingZstd, frame[:len(frame)-1]},
		{"invalid checksum", requestBodyChunkEncodingZstd, badCRC},
		{"trailing garbage", requestBodyChunkEncodingZstd, append(bytes.Clone(frame), 0x28)},
		{"zero decoded size", requestBodyChunkEncodingZstd, emptyFrame},
		{"oversized window", requestBodyChunkEncodingZstd, largeWindow},
		{"oversized declared output", requestBodyChunkEncodingZstd, largeContentSize},
		{"oversized undeclared output", requestBodyChunkEncodingZstd, largeOutput},
		{"concatenated oversized output", requestBodyChunkEncodingZstd, append(bytes.Clone(maxOutput), frame...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if decoded, err := decodeRequestBodyChunk(tc.data, tc.encoding); err == nil || decoded != nil {
				t.Fatalf("decoded %d bytes from invalid chunk: %v", len(decoded), err)
			}
		})
	}
}

func FuzzRequestBodyChunkRoundTrip(f *testing.F) {
	f.Add([]byte{'x'})
	f.Add([]byte(`{"integer":9007199254740993,"decimal":1.000000000000000000001}`))
	f.Add(bytes.Repeat([]byte("\x00world\xff"), requestBodyChunkMax/7))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > requestBodyChunkMax {
			return
		}
		data, encoding := encodeRequestBodyChunk(raw)
		if encoding == requestBodyChunkEncodingZstd && len(data) >= len(raw) {
			t.Fatalf("stored %d zstd bytes for a %d-byte chunk", len(data), len(raw))
		}
		decoded, err := decodeRequestBodyChunk(data, encoding)
		if err != nil || !bytes.Equal(decoded, raw) {
			t.Fatalf("round trip mismatch, decoded %d of %d bytes: %v", len(decoded), len(raw), err)
		}
	})
}

func FuzzDecodeRequestBodyChunk(f *testing.F) {
	frame, _ := encodeRequestBodyChunk(bytes.Repeat([]byte("checksum"), 1024))
	f.Add(frame, requestBodyChunkEncodingZstd)
	f.Add([]byte("truncated"), requestBodyChunkEncodingZstd)
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd}, requestBodyChunkEncodingRaw)
	f.Add([]byte("unknown"), int16(-1))
	f.Fuzz(func(t *testing.T, data []byte, encoding int16) {
		raw, err := decodeRequestBodyChunk(data, encoding)
		if encoding == requestBodyChunkEncodingRaw && len(data) > 0 && len(data) <= requestBodyChunkMax {
			if err != nil || !bytes.Equal(raw, data) {
				t.Fatalf("raw decoding lost input data: %v", err)
			}
			return
		}
		if err != nil {
			if raw != nil {
				t.Fatal("decoder exposed partial output")
			}
			return
		}
		if encoding != requestBodyChunkEncodingZstd || len(data) == 0 || len(data) > requestBodyChunkMax || len(raw) == 0 || len(raw) > requestBodyChunkMax {
			t.Fatalf("accepted invalid chunk: encoding %d, stored %d bytes, decoded %d bytes", encoding, len(data), len(raw))
		}
	})
}

func BenchmarkRequestBodyChunkCodec(b *testing.B) {
	message := []byte(`{"role":"user","content":"the shared history"}`)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"json", bytes.Repeat(message, requestBodyChunkMax/len(message))},
		{"base64", []byte(base64.StdEncoding.EncodeToString(requestBodyChunkTestNoise(requestBodyChunkMax * 3 / 4)))},
		{"incompressible", requestBodyChunkTestNoise(requestBodyChunkMax)},
	} {
		data, encoding := encodeRequestBodyChunk(tc.raw)
		b.Run(tc.name+"/encode", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.raw)))
			for b.Loop() {
				encodeRequestBodyChunk(tc.raw)
			}
		})
		b.Run(tc.name+"/decode", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.raw)))
			for b.Loop() {
				if _, err := decodeRequestBodyChunk(data, encoding); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func requestBodyChunkTestNoise(size int) []byte {
	data := make([]byte, size)
	random := rand.NewChaCha8([32]byte{12})
	_, _ = random.Read(data)
	return data
}
