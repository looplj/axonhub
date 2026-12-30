package anthropic

import "encoding/json"

// UnmarshalJSON preserves server-tool result objects (including search errors).
// Ordinary message and client-tool content still uses MessageContent validation.
// The citations of a document block are a setting, not a list of citations.
func (b *MessageContentBlock) UnmarshalJSON(data []byte) error {
	type blockAlias MessageContentBlock
	var wire struct {
		*blockAlias

		Content   json.RawMessage `json:"content"`
		Citations json.RawMessage `json:"citations"`
	}
	wire.blockAlias = (*blockAlias)(b)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	b.Citations, b.DocumentCitations = nil, nil
	if b.Type == "document" {
		b.DocumentCitations = wire.Citations
	} else if len(wire.Citations) > 0 {
		if err := json.Unmarshal(wire.Citations, &b.Citations); err != nil {
			return err
		}
	}
	b.Content = nil
	if len(wire.Content) == 0 || string(wire.Content) == "null" {
		return nil
	}
	b.Content = new(MessageContent)
	if isAnthropicSpecialToolResultBlock(b.Type) {
		b.Content.SetRaw(wire.Content)
		return nil
	}
	return json.Unmarshal(wire.Content, b.Content)
}
