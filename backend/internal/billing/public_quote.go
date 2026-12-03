package billing

import (
	"context"
	"sync"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// public_quote.go resolves public marketplace model quotes and applies optional
// route service-tier restrictions. Marketplace listings quote the user charge
// for a group and model while hiding non-standard service tiers that no active
// group route can execute. PublicQuote restricts a local copy of resolved
// token pricing before formatting display amounts, keeping shared catalog and
// card records unchanged for settlement.

// PublicQuoteInput selects a model quote, user rate multiplier, and optional
// route-level service-tier filter.
type PublicQuoteInput struct {
	PricingInput           // model and group selection
	RateMultiplier float64 // user pricing multiplier
	// FreeFastApplicable confirms the caller permits Standard customer quotes
	// for this model when the selected billing configuration enables free Fast.
	FreeFastApplicable bool
	// ServiceTiers restricts displayed Fast, Flex, and Ultrafast token quotes to
	// tiers supported by the caller's routes. Nil leaves all resolved tiers
	// visible.
	ServiceTiers *pricing.ServiceTierSupport
	// BillingSettings optionally supplies pre-fetched group billing settings so
	// group-wide marketplace quoting avoids repeated settings lookups per model.
	BillingSettings *pricing.BillingSettings
}

// PublicQuote resolves model prices and returns display amounts scaled by the
// requested rate multiplier. Call with a resolver that has a calculator; a
// non-nil ServiceTiers filter removes unsupported token service tiers from a
// copied resolution before display formatting.
func (r *PriceResolver) PublicQuote(ctx context.Context, input PublicQuoteInput) ModelDisplayPricing {
	if input.BillingSettings != nil {
		resolved := r.ResolveWithBillingSettings(ctx, input.PricingInput, *input.BillingSettings)
		return r.publicQuoteWithResolved(input, resolved, *input.BillingSettings)
	}
	if r != nil && input.GroupID != nil {
		if source, ok := r.pricingConfigs.(groupPricingSnapshotSource); ok {
			// Resolve prices and Free Fast from one published snapshot so a concurrent
			// administrator update cannot combine one revision's prices with another policy.
			lookup, card, settings, _, _ := source.ResolveGroupModelPricingSnapshot(ctx, *input.GroupID, input.Model, 0)
			resolved := r.resolveFromSelectedCard(input.Model, lookup, card, settings)
			return r.publicQuoteWithResolved(input, resolved, settings)
		}
	}
	settings := r.BillingSettings(ctx, input.GroupID)
	resolved := r.ResolveWithBillingSettings(ctx, input.PricingInput, settings)
	return r.publicQuoteWithResolved(input, resolved, settings)
}

// GroupPublicQuoter prepares a reusable quoting closure for one group that
// reuses BillingSettings while the underlying pricing snapshot stays unchanged
// and atomically refreshes both BillingSettings and model cards together when
// a newer pricing snapshot is published mid-listing. Unversioned custom price
// sources delegate each call to PublicQuote so mutable settings never freeze.
func (r *PriceResolver) GroupPublicQuoter(
	ctx context.Context,
	groupID int64,
) func(context.Context, PublicQuoteInput) ModelDisplayPricing {
	if r != nil {
		if source, ok := r.pricingConfigs.(groupPricingSnapshotSource); ok {
			var mu sync.Mutex
			cachedSettings, cachedSnapshotID := source.GroupBillingSettingsSnapshot(ctx, groupID)
			return func(callCtx context.Context, input PublicQuoteInput) ModelDisplayPricing {
				if input.BillingSettings != nil || input.GroupID == nil || *input.GroupID != groupID {
					return r.PublicQuote(callCtx, input)
				}
				mu.Lock()
				settings := cachedSettings
				knownID := cachedSnapshotID
				mu.Unlock()

				lookupModel, card, freshSettings, snapID, changed := source.ResolveGroupModelPricingSnapshot(callCtx, groupID, input.Model, knownID)
				if changed {
					settings = freshSettings
					mu.Lock()
					if snapID == 0 || snapID >= cachedSnapshotID {
						cachedSettings = freshSettings
						cachedSnapshotID = snapID
					}
					mu.Unlock()
				}

				resolved := r.resolveFromSelectedCard(input.Model, lookupModel, card, settings)
				return r.publicQuoteWithResolved(input, resolved, settings)
			}
		}
	}

	// Custom price sources without snapshot identifiers may mutate settings
	// independently; resolve fresh BillingSettings per model via PublicQuote.
	return func(callCtx context.Context, input PublicQuoteInput) ModelDisplayPricing {
		return r.PublicQuote(callCtx, input)
	}
}

// publicQuoteWithResolved formats one resolved model under the group's funding
// and supported-tier policies. Callers pass settings from the same pricing
// snapshot as resolved so a listing cannot combine two administrative revisions.
//
// Free Fast changes the customer quote on a copied resolution, leaving shared
// catalog and card objects available for premium provider accounting. Restricting
// tiers follows that copy so unsupported accelerated modes stay hidden. The
// independent-pricing marker follows the selected resolution through both the
// ordinary and cached group quoting paths.
func (r *PriceResolver) publicQuoteWithResolved(input PublicQuoteInput, resolved *ResolvedPricing, settings pricing.BillingSettings) ModelDisplayPricing {
	if settings.FreeOpenAIFast && input.FreeFastApplicable && pricing.ResolvedHasFastModeDisplayPricing(resolved) {
		// Apply modifiers to a local resolution; the helper copies the card and
		// base metadata so other quotes and provider costs keep premium prices.
		cloned := *resolved
		standardMultiplier := 1.0
		pricing.ApplyPricingModifiers(&cloned, &ModelPricingEntry{FastMultiplier: &standardMultiplier})
		resolved = &cloned
	}
	if input.ServiceTiers != nil && resolved != nil {
		resolved = resolved.RestrictServiceTiers(*input.ServiceTiers)
	}
	quote := r.calculator.DisplayPricingWithResolvedMultipliers(input.Model, input.RateMultiplier, resolved)
	quote.IndependentPricing = resolved.UsesIndependentPricing()
	return quote
}
