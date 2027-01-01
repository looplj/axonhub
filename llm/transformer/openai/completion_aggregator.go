package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func AggregateCompletionStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	if len(chunks) == 0 {
		data, err := json.Marshal(&llm.Response{})
		return data, llm.ResponseMeta{}, err
	}

	type choiceAccumulator struct {
		text         strings.Builder
		finishReason *string
	}

	var (
		sawResponse bool
		id          string
		model       string
		created     int64
		usage       *llm.Usage
	)
	choicesByIndex := make(map[int]*choiceAccumulator)

	for _, chunk := range chunks {
		if bytes.HasPrefix(chunk.Data, []byte("[DONE]")) {
			continue
		}

		var compResp CompletionResponse
		if err := json.Unmarshal(chunk.Data, &compResp); err != nil {
			continue
		}

		sawResponse = true

		if id == "" && compResp.ID != "" {
			id = compResp.ID
		}
		if model == "" && compResp.Model != "" {
			model = compResp.Model
		}
		if created == 0 && compResp.Created != 0 {
			created = compResp.Created
		}

		for _, choice := range compResp.Choices {
			accumulated := choicesByIndex[choice.Index]
			if accumulated == nil {
				accumulated = &choiceAccumulator{}
				choicesByIndex[choice.Index] = accumulated
			}

			accumulated.text.WriteString(choice.Text)
			if choice.FinishReason != nil {
				accumulated.finishReason = choice.FinishReason
			}
		}

		if compResp.Usage.PromptTokens > 0 || compResp.Usage.TotalTokens > 0 {
			usage = &llm.Usage{
				PromptTokens:     compResp.Usage.PromptTokens,
				CompletionTokens: compResp.Usage.CompletionTokens,
				TotalTokens:      compResp.Usage.TotalTokens,
			}
		}
	}

	if !sawResponse {
		data, err := json.Marshal(&llm.Response{})
		return data, llm.ResponseMeta{}, err
	}

	choices := make([]llm.CompletionChoice, 0, len(choicesByIndex))
	completed := len(choicesByIndex) > 0
	for _, index := range slices.Sorted(maps.Keys(choicesByIndex)) {
		accumulated := choicesByIndex[index]
		finishReason := accumulated.finishReason
		if finishReason == nil {
			completed = false
			finishReason = lo.ToPtr("stop")
		}

		choices = append(choices, llm.CompletionChoice{
			Text:         accumulated.text.String(),
			Index:        index,
			FinishReason: finishReason,
		})
	}

	response := &llm.Response{
		ID:      id,
		Model:   model,
		Object:  "text_completion",
		Created: created,
		Completion: &llm.CompletionResponse{
			Choices: choices,
		},
		Usage:       usage,
		RequestType: llm.RequestTypeCompletion,
		APIFormat:   llm.APIFormatOpenAICompletion,
	}

	data, err := json.Marshal(response)
	if err != nil {
		return nil, llm.ResponseMeta{}, err
	}

	return data, llm.ResponseMeta{
		ID:        id,
		Usage:     usage,
		Completed: completed,
	}, nil
}
