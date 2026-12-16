// 职责: 验证渠道 TransformOptions 的图片裁剪上限与步长参数校验及新建默认填充。
// 关联文件:
//   internal/server/biz/channel.go
//   internal/server/biz/channel_bulk.go
//   internal/objects/channel.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package biz

import (
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
)

func TestApplyDefaultTransformOptions(t *testing.T) {
	t.Run("populates default max images on new Mistral channels", func(t *testing.T) {
		for _, chType := range []channel.Type{channel.TypeMistralStudio, channel.TypeMistralVibe} {
			got := applyDefaultTransformOptions(chType, nil)
			require.NotNil(t, got)
			require.Equal(t, lo.ToPtr(20), got.TransformOptions.MaxImages)
			require.Nil(t, got.TransformOptions.ImagePruneBatchSize)
		}
	})

	t.Run("preserves caller-provided values on Mistral channels", func(t *testing.T) {
		for _, chType := range []channel.Type{channel.TypeMistralStudio, channel.TypeMistralVibe} {
			input := &objects.ChannelSettings{
				TransformOptions: objects.TransformOptions{
					MaxImages: lo.ToPtr(8),
				},
			}
			got := applyDefaultTransformOptions(chType, input)
			require.Same(t, input, got)
			require.Equal(t, lo.ToPtr(8), got.TransformOptions.MaxImages)
			require.Nil(t, got.TransformOptions.ImagePruneBatchSize)
		}
	})

	t.Run("leaves non-Mistral channels disabled by default", func(t *testing.T) {
		require.Nil(t, applyDefaultTransformOptions(channel.TypeOpenai, nil))
		input := &objects.ChannelSettings{}
		got := applyDefaultTransformOptions(channel.TypeAnthropic, input)
		require.Same(t, input, got)
		require.Nil(t, got.TransformOptions.MaxImages)
		require.Nil(t, got.TransformOptions.ImagePruneBatchSize)
	})
}

func TestValidateTransformOptions(t *testing.T) {
	t.Run("accepts unset image pruning options", func(t *testing.T) {
		require.NoError(t, ValidateTransformOptions(nil))
		require.NoError(t, ValidateTransformOptions(&objects.ChannelSettings{}))
	})

	t.Run("accepts valid max images with or without batch size", func(t *testing.T) {
		require.NoError(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages: lo.ToPtr(20),
			},
		}))
		require.NoError(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(20),
				ImagePruneBatchSize: lo.ToPtr(5),
			},
		}))
		require.NoError(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(8),
				ImagePruneBatchSize: lo.ToPtr(8),
			},
		}))
	})

	t.Run("rejects non-positive or out-of-range values", func(t *testing.T) {
		require.Error(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages: lo.ToPtr(0),
			},
		}))
		require.Error(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages: lo.ToPtr(-1),
			},
		}))
		require.Error(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				ImagePruneBatchSize: lo.ToPtr(4),
			},
		}))
		require.Error(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(20),
				ImagePruneBatchSize: lo.ToPtr(0),
			},
		}))
		require.Error(t, ValidateTransformOptions(&objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(20),
				ImagePruneBatchSize: lo.ToPtr(21),
			},
		}))
	})
}

func TestChannelService_MistralDefaultMaxImages(t *testing.T) {
	svc, client := setupTestChannelService(t)
	defer client.Close()

	ctx := channelAutoPriceTestContext(client)

	for _, chType := range []channel.Type{channel.TypeMistralStudio, channel.TypeMistralVibe} {
		// Mirror the frontend Create Channel form, which sends non-nil Settings
		// (e.g. apiKeyStrategy) without setting TransformOptions.MaxImages.
		created, err := svc.CreateChannel(ctx, ent.CreateChannelInput{
			Type:             chType,
			Name:             "create-" + string(chType),
			BaseURL:          lo.ToPtr("https://api.mistral.ai/v1"),
			Credentials:      objects.ChannelCredentials{APIKeys: objects.NewChannelAPIKeys("test-key")},
			SupportedModels:  []string{"mistral-small-latest"},
			DefaultTestModel: "mistral-small-latest",
			Settings: &objects.ChannelSettings{
				APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategySticky),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, created.Settings)
		require.Equal(t, lo.ToPtr(20), created.Settings.TransformOptions.MaxImages)
		require.Nil(t, created.Settings.TransformOptions.ImagePruneBatchSize)

		// Clearing MaxImages through UpdateChannelSettings must not re-apply the default.
		updated, err := svc.UpdateChannelSettings(ctx, created.ID, &UpdateChannelSettingsInput{
			TransformOptions: &objects.TransformOptions{},
		})
		require.NoError(t, err)
		require.NotNil(t, updated.Settings)
		require.Nil(t, updated.Settings.TransformOptions.MaxImages)
	}

	// BulkImportChannels should apply the same default for both Mistral types.
	res, err := svc.BulkImportChannels(ctx, []*BulkImportChannelItem{
		{
			Type:             string(channel.TypeMistralStudio),
			Name:             "import-mistral-studio",
			BaseURL:          lo.ToPtr("https://api.mistral.ai/v1"),
			APIKey:           lo.ToPtr("test-key"),
			SupportedModels:  []string{"mistral-small-latest"},
			DefaultTestModel: "mistral-small-latest",
		},
		{
			Type:             string(channel.TypeMistralVibe),
			Name:             "import-mistral-vibe",
			BaseURL:          lo.ToPtr("https://api.mistral.ai/v1"),
			APIKey:           lo.ToPtr("test-key"),
			SupportedModels:  []string{"mistral-large-4-0"},
			DefaultTestModel: "mistral-large-4-0",
		},
		{
			Type:             string(channel.TypeOpenai),
			Name:             "import-openai",
			BaseURL:          lo.ToPtr("https://api.openai.com/v1"),
			APIKey:           lo.ToPtr("test-key"),
			SupportedModels:  []string{"gpt-4o"},
			DefaultTestModel: "gpt-4o",
		},
	})
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Len(t, res.Channels, 3)

	for _, ch := range res.Channels[:2] {
		require.NotNil(t, ch.Settings)
		require.NotNil(t, ch.Settings.ModelMappings)
		require.Equal(t, lo.ToPtr(20), ch.Settings.TransformOptions.MaxImages)
		require.Nil(t, ch.Settings.TransformOptions.ImagePruneBatchSize)
	}
	// Non-Mistral channels preserve Ent's default ChannelSettings instead of writing nil.
	require.NotNil(t, res.Channels[2].Settings)
	require.NotNil(t, res.Channels[2].Settings.ModelMappings)
	require.Nil(t, res.Channels[2].Settings.TransformOptions.MaxImages)
}
