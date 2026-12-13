// 职责: 在 Interactions 和统一请求之间转换生成参数与函数选择约束。
// 关联文件:
//
//	llm/transformer/interactions/inbound.go
//	llm/transformer/interactions/convert.go
//	llm/tools.go
package interactions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
)

type allowedTools struct {
	Mode  string   `json:"mode"`
	Tools []string `json:"tools"`
}

type toolChoiceConfig struct {
	Allowed *allowedTools `json:"allowed_tools"`
}

// Decode integers directly so large seeds never pass through float64. Keep
// provider-specific media options separate from the portable generation fields.
func applyGeneration(r *llm.Request, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var config struct {
		Temperature       *float64        `json:"temperature"`
		TopP              *float64        `json:"top_p"`
		Seed              *int64          `json:"seed"`
		MaxOutputTokens   *int64          `json:"max_output_tokens"`
		StopSequences     []string        `json:"stop_sequences"`
		ThinkingLevel     string          `json:"thinking_level"`
		ThinkingSummaries *string         `json:"thinking_summaries"`
		Choice            json.RawMessage `json:"tool_choice"`
		Image             json.RawMessage `json:"image_config"`
		Video             json.RawMessage `json:"video_config"`
		StreamArguments   *bool           `json:"stream_function_call_arguments"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return fmt.Errorf("invalid generation_config: %w", err)
	}
	r.Temperature, r.TopP, r.Seed = config.Temperature, config.TopP, config.Seed
	r.MaxCompletionTokens = config.MaxOutputTokens
	r.ReasoningEffort, r.ReasoningSummary = config.ThinkingLevel, config.ThinkingSummaries
	if config.StopSequences != nil {
		r.Stop = &llm.Stop{MultipleStop: config.StopSequences}
	}
	native := make(map[string]any)
	if config.Image != nil {
		native["image_config"] = config.Image
	}
	if config.Video != nil {
		native["video_config"] = config.Video
	}
	if config.StreamArguments != nil {
		native["stream_function_call_arguments"] = *config.StreamArguments
	}
	r.TransformerMetadata[generationKey] = native
	if len(config.Choice) == 0 || string(config.Choice) == "null" {
		return nil
	}
	var mode string
	var choice llm.ToolChoice
	if err := json.Unmarshal(config.Choice, &mode); err != nil {
		var cfg toolChoiceConfig
		if err := json.Unmarshal(config.Choice, &cfg); err != nil || cfg.Allowed == nil || len(cfg.Allowed.Tools) == 0 {
			return fmt.Errorf("tool_choice.allowed_tools requires a list of function names")
		}
		mode = cfg.Allowed.Mode
		if mode == "" {
			mode = "auto"
		}
		choice.NamedToolChoice = &llm.NamedToolChoice{Type: "allowed_tools"}
		allowed := make(map[string]bool, len(cfg.Allowed.Tools))
		for _, name := range cfg.Allowed.Tools {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("empty allowed tool name")
			}
			if _, exists := allowed[name]; exists {
				return fmt.Errorf("duplicate allowed tool %q", name)
			}
			allowed[name] = false
			choice.Tools = append(choice.Tools, llm.ToolOption{Type: llm.ToolTypeFunction, Name: name})
		}
		// Anthropic only receives the choice mode, and Gemini Contents only
		// honors allowedFunctionNames in ANY mode. Limit the declarations too
		// so converting a restricted request never enables additional calls.
		r.Tools = lo.Filter(r.Tools, func(tool llm.Tool, _ int) bool {
			if _, ok := allowed[tool.Function.Name]; !ok {
				return false
			}
			allowed[tool.Function.Name] = true
			return true
		})
		for _, name := range cfg.Allowed.Tools {
			if !allowed[name] {
				return fmt.Errorf("allowed tool %q has no matching function declaration", name)
			}
		}
	}
	if len(r.Tools) == 0 && mode != "none" && mode != "auto" {
		return fmt.Errorf("tool_choice %q requires a function declaration", mode)
	}
	switch mode {
	case "any":
		mode = "required"
	case "auto", "none":
	case "validated":
		mode = "auto"
		for i := range r.Tools {
			r.Tools[i].Function.Strict = lo.ToPtr(true)
		}
	default:
		return fmt.Errorf("unsupported tool_choice mode %q", mode)
	}
	choice.ToolChoice = &mode
	r.ToolChoice = &choice
	return nil
}

func wireToolChoice(r *llm.Request) (any, error) {
	choice := r.ToolChoice
	mode := "auto"
	var names []string
	if choice != nil {
		if choice.ToolChoice != nil {
			mode = *choice.ToolChoice
		}
		if named := choice.NamedToolChoice; named != nil {
			switch named.Type {
			case llm.ToolTypeFunction:
				if strings.TrimSpace(named.Function.Name) == "" {
					return nil, fmt.Errorf("missing function name in tool_choice")
				}
				return toolChoiceConfig{Allowed: &allowedTools{Mode: "any", Tools: []string{named.Function.Name}}}, nil
			case "allowed_tools":
				if len(choice.Tools) == 0 {
					return nil, fmt.Errorf("empty tool_choice.allowed_tools")
				}
			default:
				return nil, fmt.Errorf("unsupported tool_choice type %q", named.Type)
			}
		}
		if choice.ToolChoice == nil && len(choice.Tools) == 0 {
			return nil, fmt.Errorf("empty tool_choice")
		}
		for _, tool := range choice.Tools {
			if tool.Type != llm.ToolTypeFunction || strings.TrimSpace(tool.Name) == "" {
				return nil, fmt.Errorf("Interactions tool_choice requires named functions")
			}
			names = append(names, tool.Name)
		}
	}
	switch mode {
	case "required":
		mode = "any"
	case "auto":
		for _, tool := range r.Tools {
			if lo.FromPtr(tool.Function.Strict) {
				mode = "validated"
				break
			}
		}
	case "none", "any", "validated":
	default:
		return nil, fmt.Errorf("unsupported tool_choice mode %q", mode)
	}
	if len(names) != 0 {
		return toolChoiceConfig{Allowed: &allowedTools{Mode: mode, Tools: names}}, nil
	}
	if choice == nil && mode == "auto" {
		return nil, nil
	}
	return mode, nil
}
