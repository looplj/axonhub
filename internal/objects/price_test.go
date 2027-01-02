package objects

import (
	"testing"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelPrice_Equals(t *testing.T) {
	d1 := decimal.NewFromFloat(0.01)
	d2 := decimal.NewFromFloat(0.02)
	upTo1000 := int64(1000)

	tests := []struct {
		name     string
		p1       ModelPrice
		p2       ModelPrice
		expected bool
	}{
		{
			name: "Equal simple",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode:         PricingModeUsagePerUnit,
							UsagePerUnit: &d1,
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode:         PricingModeUsagePerUnit,
							UsagePerUnit: &d1,
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "Not equal mode",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeFlatFee,
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeUsagePerUnit,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "Not equal usage per unit",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode:         PricingModeUsagePerUnit,
							UsagePerUnit: &d1,
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode:         PricingModeUsagePerUnit,
							UsagePerUnit: &d2,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "Equal tiered",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeTiered,
							UsageTiered: &TieredPricing{
								Tiers: []PriceTier{
									{UpTo: &upTo1000, PricePerUnit: d1},
									{UpTo: nil, PricePerUnit: d2},
								},
							},
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeTiered,
							UsageTiered: &TieredPricing{
								Tiers: []PriceTier{
									{UpTo: &upTo1000, PricePerUnit: d1},
									{UpTo: nil, PricePerUnit: d2},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "Not equal tiered price",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeTiered,
							UsageTiered: &TieredPricing{
								Tiers: []PriceTier{
									{UpTo: &upTo1000, PricePerUnit: d1},
								},
							},
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeUsage,
						Pricing: Pricing{
							Mode: PricingModeTiered,
							UsageTiered: &TieredPricing{
								Tiers: []PriceTier{
									{UpTo: &upTo1000, PricePerUnit: d2},
								},
							},
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "Equal with variants",
			p1: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeWriteCachedTokens,
						Pricing: Pricing{
							Mode: PricingModeFlatFee,
						},
						PromptWriteCacheVariants: []PromptWriteCacheVariant{
							{
								VariantCode: PromptWriteCacheVariantCode5Min,
								Pricing: Pricing{
									Mode:         PricingModeUsagePerUnit,
									UsagePerUnit: &d1,
								},
							},
						},
					},
				},
			},
			p2: ModelPrice{
				Items: []ModelPriceItem{
					{
						ItemCode: PriceItemCodeWriteCachedTokens,
						Pricing: Pricing{
							Mode: PricingModeFlatFee,
						},
						PromptWriteCacheVariants: []PromptWriteCacheVariant{
							{
								VariantCode: PromptWriteCacheVariantCode5Min,
								Pricing: Pricing{
									Mode:         PricingModeUsagePerUnit,
									UsagePerUnit: &d1,
								},
							},
						},
					},
				},
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.p1.Equals(tt.p2))
			assert.Equal(t, tt.expected, tt.p2.Equals(tt.p1))
		})
	}
}

func TestModelPrice_EqualsVolume(t *testing.T) {
	d1 := decimal.NewFromFloat(0.01)
	d2 := decimal.NewFromFloat(0.02)
	upTo1000 := int64(1000)

	p1 := ModelPrice{
		Items: []ModelPriceItem{
			{
				ItemCode: PriceItemCodeUsage,
				Pricing: Pricing{
					Mode: PricingModeVolume,
					UsageTiered: &TieredPricing{
						Tiers: []PriceTier{
							{UpTo: &upTo1000, PricePerUnit: d1},
							{UpTo: nil, PricePerUnit: d2},
						},
					},
				},
			},
		},
	}

	p2 := ModelPrice{
		Items: []ModelPriceItem{
			{
				ItemCode: PriceItemCodeUsage,
				Pricing: Pricing{
					Mode: PricingModeVolume,
					UsageTiered: &TieredPricing{
						Tiers: []PriceTier{
							{UpTo: &upTo1000, PricePerUnit: d1},
							{UpTo: nil, PricePerUnit: d2},
						},
					},
				},
			},
		},
	}

	assert.True(t, p1.Equals(p2))

	// Different mode should not be equal
	p3 := ModelPrice{
		Items: []ModelPriceItem{
			{
				ItemCode: PriceItemCodeUsage,
				Pricing: Pricing{
					Mode: PricingModeVolume,
					UsageTiered: &TieredPricing{
						Tiers: []PriceTier{
							{UpTo: &upTo1000, PricePerUnit: d1},
							{UpTo: nil, PricePerUnit: d2},
						},
					},
				},
			},
		},
	}

	p4 := ModelPrice{
		Items: []ModelPriceItem{
			{
				ItemCode: PriceItemCodeUsage,
				Pricing: Pricing{
					Mode: PricingModeTiered,
					UsageTiered: &TieredPricing{
						Tiers: []PriceTier{
							{UpTo: &upTo1000, PricePerUnit: d1},
							{UpTo: nil, PricePerUnit: d2},
						},
					},
				},
			},
		},
	}

	assert.False(t, p3.Equals(p4))
}

func TestModelPrice_Validate(t *testing.T) {
	t.Run("flat_fee requires flatFee", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing:  Pricing{Mode: PricingModeFlatFee},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "flatFee is required")
	})

	t.Run("usage_per_unit requires usagePerUnit", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing:  Pricing{Mode: PricingModeUsagePerUnit},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "usagePerUnit is required")
	})

	t.Run("tiered requires last upTo null and others non-null", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing: Pricing{
						Mode: PricingModeTiered,
						UsageTiered: &TieredPricing{
							Tiers: []PriceTier{
								{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.01)},
								{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.02)},
							},
						},
					},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tiers[0].upTo is required")
	})

	t.Run("tiered last upTo must be null", func(t *testing.T) {
		upTo1000 := int64(1000)
		upTo2000 := int64(2000)
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing: Pricing{
						Mode: PricingModeTiered,
						UsageTiered: &TieredPricing{
							Tiers: []PriceTier{
								{UpTo: &upTo1000, PricePerUnit: decimal.NewFromFloat(0.01)},
								{UpTo: &upTo2000, PricePerUnit: decimal.NewFromFloat(0.02)},
							},
						},
					},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tiers[1].upTo must be null")
	})

	t.Run("tiered upTo must increase", func(t *testing.T) {
		tests := []struct {
			name    string
			tiers   []PriceTier
			wantErr string
		}{
			{
				name: "increasing",
				tiers: []PriceTier{
					{UpTo: lo.ToPtr(int64(500)), PricePerUnit: decimal.NewFromFloat(0.01)},
					{UpTo: lo.ToPtr(int64(1000)), PricePerUnit: decimal.NewFromFloat(0.02)},
					{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.03)},
				},
			},
			{
				name: "decreasing",
				tiers: []PriceTier{
					{UpTo: lo.ToPtr(int64(1000)), PricePerUnit: decimal.NewFromFloat(0.01)},
					{UpTo: lo.ToPtr(int64(500)), PricePerUnit: decimal.NewFromFloat(0.02)},
					{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.03)},
				},
				wantErr: "tiers[1].upTo must be greater than tiers[0].upTo",
			},
			{
				name: "equal",
				tiers: []PriceTier{
					{UpTo: lo.ToPtr(int64(1000)), PricePerUnit: decimal.NewFromFloat(0.01)},
					{UpTo: lo.ToPtr(int64(1000)), PricePerUnit: decimal.NewFromFloat(0.02)},
					{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.03)},
				},
				wantErr: "tiers[1].upTo must be greater than tiers[0].upTo",
			},
			{
				name: "negative",
				tiers: []PriceTier{
					{UpTo: lo.ToPtr(int64(-5)), PricePerUnit: decimal.NewFromFloat(0.01)},
					{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.02)},
				},
				wantErr: "tiers[0].upTo must be greater than 0",
			},
			{
				name: "zero",
				tiers: []PriceTier{
					{UpTo: lo.ToPtr(int64(0)), PricePerUnit: decimal.NewFromFloat(0.01)},
					{UpTo: nil, PricePerUnit: decimal.NewFromFloat(0.02)},
				},
				wantErr: "tiers[0].upTo must be greater than 0",
			},
		}

		for _, mode := range []PricingMode{PricingModeTiered, PricingModeVolume} {
			for _, tt := range tests {
				t.Run(string(mode)+"/"+tt.name, func(t *testing.T) {
					mp := ModelPrice{
						Items: []ModelPriceItem{
							{
								ItemCode: PriceItemCodeUsage,
								Pricing: Pricing{
									Mode:        mode,
									UsageTiered: &TieredPricing{Tiers: tt.tiers},
								},
							},
						},
					}

					err := mp.Validate()
					if tt.wantErr == "" {
						require.NoError(t, err)
						return
					}

					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
				})
			}
		}
	})

	t.Run("volume requires usageTiered", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing:  Pricing{Mode: PricingModeVolume},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "usageTiered is required")
	})

	t.Run("volume validates tiers same as tiered", func(t *testing.T) {
		upTo1000 := int64(1000)
		upTo2000 := int64(2000)
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing: Pricing{
						Mode: PricingModeVolume,
						UsageTiered: &TieredPricing{
							Tiers: []PriceTier{
								{UpTo: &upTo1000, PricePerUnit: decimal.NewFromFloat(0.01)},
								{UpTo: &upTo2000, PricePerUnit: decimal.NewFromFloat(0.02)},
							},
						},
					},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tiers[1].upTo must be null")
	})

	t.Run("variant pricing is also validated", func(t *testing.T) {
		d := decimal.NewFromFloat(0.01)
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeWriteCachedTokens,
					Pricing:  Pricing{Mode: PricingModeUsagePerUnit, UsagePerUnit: &d},
					PromptWriteCacheVariants: []PromptWriteCacheVariant{
						{
							VariantCode: PromptWriteCacheVariantCode5Min,
							Pricing:     Pricing{Mode: PricingModeUsagePerUnit},
						},
					},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "promptWriteCacheVariants[0]")
		assert.Contains(t, err.Error(), "usagePerUnit is required")
	})

	t.Run("write-cache item with empty mode and variants is valid", func(t *testing.T) {
		d5m := decimal.NewFromFloat(2.5)
		d1h := decimal.NewFromFloat(3.5)
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing:  Pricing{Mode: PricingModeUsagePerUnit, UsagePerUnit: &d5m},
				},
				{
					// Mixed-TTL cache write: no aggregate rate is a safe fallback,
					// so the variants carry the only rates.
					ItemCode: PriceItemCodeWriteCachedTokens,
					Pricing:  Pricing{},
					PromptWriteCacheVariants: []PromptWriteCacheVariant{
						{
							VariantCode: PromptWriteCacheVariantCode5Min,
							Pricing:     Pricing{Mode: PricingModeUsagePerUnit, UsagePerUnit: &d5m},
						},
						{
							VariantCode: PromptWriteCacheVariantCode1Hour,
							Pricing:     Pricing{Mode: PricingModeUsagePerUnit, UsagePerUnit: &d1h},
						},
					},
				},
			},
		}

		require.NoError(t, mp.Validate())
	})

	t.Run("empty mode without variants is invalid", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeWriteCachedTokens,
					Pricing:  Pricing{},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mode is required")
	})

	t.Run("empty mode on non-write-cache item is invalid", func(t *testing.T) {
		mp := ModelPrice{
			Items: []ModelPriceItem{
				{
					ItemCode: PriceItemCodeUsage,
					Pricing:  Pricing{},
				},
			},
		}

		err := mp.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mode is required")
	})
}

func TestPricing_TierBasis(t *testing.T) {
	pricing := func(mode PricingMode, basis *TierBasis) Pricing {
		return Pricing{Mode: mode, TierBasis: basis, UsageTiered: &TieredPricing{Tiers: []PriceTier{
			{UpTo: lo.ToPtr(int64(200_000)), PricePerUnit: decimal.NewFromInt(2)},
			{PricePerUnit: decimal.NewFromInt(4)},
		}}}
	}
	unset := pricing(PricingModeVolume, nil)
	itemTokens := pricing(PricingModeVolume, lo.ToPtr(TierBasisItemTokens))
	inputLength := pricing(PricingModeVolume, lo.ToPtr(TierBasisInputLength))

	t.Run("a changed setting is a changed price", func(t *testing.T) {
		assert.True(t, unset.Equals(&itemTokens), "an unset basis is the default")
		assert.False(t, unset.Equals(&inputLength))
		assert.False(t, inputLength.Equals(&itemTokens))

		inVariant := func(p Pricing) ModelPrice {
			return ModelPrice{Items: []ModelPriceItem{{
				ItemCode:                 PriceItemCodeWriteCachedTokens,
				PromptWriteCacheVariants: []PromptWriteCacheVariant{{VariantCode: PromptWriteCacheVariantCode5Min, Pricing: p}},
			}}}
		}
		before := inVariant(unset)
		assert.False(t, before.Equals(inVariant(inputLength)))

		inSchedule := func(p Pricing) ModelPrice {
			return ModelPrice{Schedule: &PriceSchedule{Timezone: "UTC", Overrides: []PriceOverride{{
				Items: []ModelPriceItem{{ItemCode: PriceItemCodeUsage, Pricing: p}},
			}}}}
		}
		before = inSchedule(unset)
		assert.False(t, before.Equals(inSchedule(inputLength)))
	})

	t.Run("input length is for volume tiers only", func(t *testing.T) {
		require.NoError(t, unset.Validate())
		require.NoError(t, itemTokens.Validate())
		require.NoError(t, inputLength.Validate())

		segmented := pricing(PricingModeTiered, lo.ToPtr(TierBasisInputLength))
		require.ErrorContains(t, segmented.Validate(), "requires pricing mode usage_volume")

		unknown := pricing(PricingModeVolume, lo.ToPtr(TierBasis("total_tokens")))
		require.ErrorContains(t, unknown.Validate(), "unknown tierBasis: total_tokens")
	})
}
