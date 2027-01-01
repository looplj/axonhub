// 职责: 适配 Mistral /v1/embeddings 的请求字段差异（dimensions→output_dimension、剔除 user、注入清理后 metadata）与 base64 编码响应兼容。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/mistral/request.go
//   llm/transformer/openai/embedding.go
//   llm/embedding.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Mistral 对 embeddings 请求体执行 extra_forbidden 校验，dimensions 与 user 会触发 422。
//   当客户端请求 encoding_format="base64" 时，Mistral 仍可能返回浮点数组，响应侧会将其按 OpenAI 规范编码为 little-endian float32 base64。

package mistral

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const mistralEmbeddingEncodingFormatKey = "mistral_embedding_encoding_format"

func rewriteEmbeddingRequest(httpReq *httpclient.Request, llmReq *llm.Request) (*httpclient.Request, error) {
	if httpReq == nil {
		return nil, nil
	}

	body, err := rewriteEmbeddingRequestBody(httpReq.Body, llmReq)
	if err != nil {
		return nil, err
	}
	httpReq.Body = body

	if llmReq != nil && llmReq.Embedding != nil && strings.EqualFold(strings.TrimSpace(llmReq.Embedding.EncodingFormat), "base64") {
		if httpReq.Metadata == nil {
			httpReq.Metadata = map[string]string{}
		}
		httpReq.Metadata[mistralEmbeddingEncodingFormatKey] = "base64"
	}

	return httpReq, nil
}

func rewriteEmbeddingRequestBody(body []byte, llmReq *llm.Request) ([]byte, error) {
	var err error

	if dims := gjson.GetBytes(body, "dimensions"); dims.Exists() {
		if !gjson.GetBytes(body, "output_dimension").Exists() {
			body, err = sjson.SetRawBytes(body, "output_dimension", []byte(dims.Raw))
			if err != nil {
				return nil, err
			}
		}
		body, err = sjson.DeleteBytes(body, "dimensions")
		if err != nil {
			return nil, err
		}
	}

	body, err = sjson.DeleteBytes(body, "user")
	if err != nil {
		return nil, err
	}

	if llmReq != nil && len(llmReq.Metadata) > 0 {
		body, err = applyRequestMetadata(body, llmReq.Metadata)
		if err != nil {
			return nil, err
		}
	}

	return sanitizeMetadata(body)
}

func applyRequestMetadata(body []byte, metadata map[string]string) ([]byte, error) {
	if len(metadata) == 0 {
		return body, nil
	}

	cleaned := make(map[string]string, len(metadata))
	for k, v := range metadata {
		if v == "" {
			continue
		}
		cleaned[k] = v
	}
	if len(cleaned) == 0 {
		return body, nil
	}

	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "metadata", encoded)
}

func (t *OutboundTransformer) transformEmbeddingResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	resp, err := t.Outbound.TransformResponse(ctx, httpResp)
	if err != nil {
		return nil, err
	}

	if resp == nil || resp.Embedding == nil || httpResp.Request == nil || httpResp.Request.Metadata == nil {
		return resp, nil
	}

	if httpResp.Request.Metadata[mistralEmbeddingEncodingFormatKey] != "base64" {
		return resp, nil
	}

	for i := range resp.Embedding.Data {
		emb := &resp.Embedding.Data[i].Embedding
		if emb.Base64 == "" && len(emb.Embedding) > 0 {
			emb.Base64 = encodeFloat64SliceAsFloat32Base64(emb.Embedding)
			emb.Embedding = nil
		}
	}

	return resp, nil
}

func encodeFloat64SliceAsFloat32Base64(values []float64) string {
	buf := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(float32(v)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}
