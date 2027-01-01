package orchestrator

import (
	"context"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func applyResponsesContinuationPreviousID(body, effective []byte) ([]byte, error) {
	if previous := gjson.GetBytes(effective, "previous_response_id"); previous.Exists() {
		return sjson.SetRawBytes(body, "previous_response_id", []byte(previous.Raw))
	}

	return sjson.DeleteBytes(body, "previous_response_id")
}

func applyResponsesContinuationBody(p *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawRequest("apply_responses_continuation_body", func(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
		c := p.state.ResponsesContinuation
		if c == nil || c.previous == "" || !responses.IsResponsesFormat(llm.APIFormat(request.APIFormat)) {
			return request, nil
		}
		if p.state.SkipRequestBodyPassThrough {
			body, err := applyResponsesContinuationPreviousID(request.Body, c.effective)
			if err != nil {
				return nil, err
			}
			request.Body = body
			return request, nil
		}
		effective, err := mergePassThroughRequestBodyWithPromptProtection(c.effective, p.state.LlmRequest.APIFormat, p.GetCurrentModelID(), p.state.PromptProtectionMaskRules)
		if err != nil {
			return request, nil //nolint:nilerr // Keep the already-transformed protected body.
		}
		if p.state.PromptProtectionBodyCheck != nil {
			if err := p.state.PromptProtectionBodyCheck.validateExpanded(ctx, effective); err != nil {
				return request, nil //nolint:nilerr // Keep the already-transformed protected body.
			}
		}
		body := request.Body
		if input := gjson.GetBytes(effective, "input"); input.Exists() {
			body, err = sjson.SetRawBytes(body, "input", []byte(input.Raw))
			if err != nil {
				return nil, err
			}
		}
		body, err = applyResponsesContinuationPreviousID(body, effective)
		if err != nil {
			return nil, err
		}
		request.Body = body
		return request, nil
	})
}
