package pricing

import "slices"

// customer_pricing.go separates accelerated request tiers from customer token
// prices. The gateway selects upstream service tiers independently of the price
// card used for customer funding. CustomerServiceTier selects standard amounts
// for accelerated usage, while WithStandardAcceleration prepares the matching
// public quote from the resolved card, including its configured context ranges.
//
// Catalog records also supply provider cost accounting and routing eligibility.
// Customer quotes therefore copy affected records and retain tier availability
// and calendar windows. Their acceleration factors become one, while ordinary
// calendar rules, context amounts, and configured funding factors
// continue through the existing calculation paths. Source prices remain usable
// for provider accounting after a customer quote has been built.

// CustomerServiceTier selects the price tier used for customer token charges.
// Fast, Priority, and Ultrafast use standard amounts; other normalized tiers
// retain their pricing rules. Callers retain the upstream tier in usage metadata.
func CustomerServiceTier(tier string) string {
	tier = NormalizeBillingServiceTier(tier)
	switch tier {
	case "fast", "priority", "ultrafast":
		return ""
	default:
		return tier
	}
}

// WithStandardAcceleration returns token pricing with standard customer amounts
// for Fast and Ultrafast. Nil and non-token resolutions pass through unchanged.
// The returned resolution copies affected base records and card modifiers before
// display construction, so provider calculations can reuse the source prices.
//
// Configured intervals read card modifiers again when materialized, so the copied
// card also carries unit Fast factors. Catalog tier dates and availability remain
// attached to the copied base; this keeps unsupported or inactive tiers hidden
// while allowing supported tiers to quote the same amounts as Standard.
func (r *ResolvedPricing) WithStandardAcceleration() *ResolvedPricing {
	if r == nil || r.Mode != BillingModeToken {
		return r
	}
	out := *r
	out.BasePricing = standardAccelerationPrices(r.BasePricing)
	if r.ConfigPricing != nil {
		card := r.ConfigPricing.Clone()
		if card.FastMultiplier != nil {
			card.FastMultiplier = new(1.0)
		}
		if card.FastModeMultiplier != nil {
			card.FastModeMultiplier = new(1.0)
		}
		if card.UltrafastMultiplier != nil {
			card.UltrafastMultiplier = new(1.0)
		}
		out.ConfigPricing = &card
	}
	return &out
}

// standardAccelerationPrices copies token prices for customer display while
// retaining the catalog's available service tiers. A nil record remains nil.
// Legacy Fast support receives a unit factor, and dated catalog acceleration
// rules keep their windows with a unit factor replacing their amount overrides.
//
// Context records receive the same treatment because display construction can
// select them before applying service-tier rules. Independent calendar
// adjustments continue to use their source rules; shared maps and pointers are
// retained only where this transformation leaves them unchanged.
func standardAccelerationPrices(price *ModelPricing) *ModelPricing {
	if price == nil {
		return nil
	}
	out := *price
	if price.UltrafastMultiplier != nil {
		out.UltrafastMultiplier = new(1.0)
	}
	if hasLegacyFastDisplayPricing(price) {
		out.FastModeMultiplier = new(1.0)
		out.FastMultiplier = new(1.0)
	}
	out.ServiceTierPrices = slices.Clone(price.ServiceTierPrices)
	for i := range out.ServiceTierPrices {
		row := &out.ServiceTierPrices[i]
		if row.Tier != "" && CustomerServiceTier(row.Tier) == "" {
			// Retain the tier's date window while replacing every amount override;
			// otherwise a bucket-specific quote could still surcharge the customer.
			row.Factor = new(1.0)
			row.TextFactor = nil
			row.Factors = nil
			row.Amounts = nil
		}
	}
	out.ContextPrices = slices.Clone(price.ContextPrices)
	for i := range out.ContextPrices {
		out.ContextPrices[i].Pricing = standardAccelerationPrices(out.ContextPrices[i].Pricing)
	}
	return &out
}
