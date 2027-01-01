package provider_quota

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDetectProviderFromURL_Synthetic(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://api.synthetic.new"},
		{"subdomain", "https://us-east.api.synthetic.new"},
		{"with path", "https://api.synthetic.new/v1/chat/completions"},
		{"with port", "https://api.synthetic.new:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "synthetic", result)
		})
	}
}

func TestDetectProviderFromURL_NeuralWatt(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://api.neuralwatt.com"},
		{"subdomain", "https://us.api.neuralwatt.com"},
		{"with path", "https://api.neuralwatt.com/v1"},
		{"with port", "https://api.neuralwatt.com:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "neuralwatt", result)
		})
	}
}

func TestDetectProviderFromURL_Unknown(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"unknown domain", "https://api.unknown-provider.com"},
		{"openai domain", "https://api.openai.com"},
		{"generic domain", "https://example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "", result)
		})
	}
}

func TestDetectProviderFromURL_Empty(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"empty string", ""},
		{"whitespace only", "   "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "", result)
		})
	}
}

func TestDetectProviderFromURL_Malformed(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"just host no scheme", "api.synthetic.new"},
		{"garbage", "://invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "", result)
		})
	}
}

func TestDetectProviderFromURL_FalsePositives(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"fake synthetic", "https://fakeapi.synthetic.new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "", result)
		})
	}
}

func TestDetectProviderFromURL_CharmHyper(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://hyper.charm.land"},
		{"subdomain", "https://custom.hyper.charm.land"},
		{"with path", "https://hyper.charm.land/v1/credits"},
		{"http scheme", "http://hyper.charm.land"},
		{"with port", "https://hyper.charm.land:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "charm_hyper", result)
		})
	}
}

func TestDetectProviderFromURL_DeepSeek(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://api.deepseek.com"},
		{"with version path", "https://api.deepseek.com/v1"},
		{"anthropic path", "https://api.deepseek.com/anthropic"},
		{"with port", "https://api.deepseek.com:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "deepseek", result)
		})
	}
}

func TestDetectProviderFromURL_Apertis(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://api.apertis.ai"},
		{"with path", "https://api.apertis.ai/v1/chat"},
		{"http scheme", "http://api.apertis.ai"},
		{"subdomain", "https://us.api.apertis.ai"},
		{"with port", "https://api.apertis.ai:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "apertis", result)
		})
	}
}

func TestDetectProviderFromURL_DLNew(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{"exact domain", "https://api.dl.new"},
		{"with path", "https://api.dl.new/v1"},
		{"with port", "https://api.dl.new:443"},
		{"subdomain", "https://us.api.dl.new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DetectProviderFromURL(tt.baseURL)
			require.Equal(t, "dl_new", result)
		})
	}
}
