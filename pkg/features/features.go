package features

import (
	"fmt"
)

type FeatureGate struct {
	Name    string
	Address [32]byte
}

type FeatureActivationInfo struct {
	Enabled        bool
	ActivationSlot uint64
}

type Features map[FeatureGate]FeatureActivationInfo

// === FUNCTION ANALYSIS ===
// Complexity Score: 2
// Risk Level: Low
// Status: Verified
//
// Summary: Creates new empty Features map with default configuration
//
// Preconditions:
// - None
//
// Postconditions:
// - Returns initialized Features map ready for feature management
//
// State Changes:
// - Allocates new map structure
// === END ANALYSIS ===
func NewFeaturesDefault() *Features {
	newMap := make(Features, 0)
	return &newMap
}

// === METHOD ANALYSIS ===
// Complexity Score: 2
// Risk Level: High
// Status: Verified
//
// Summary: Enables a feature gate at specified activation slot
//
// Preconditions:
// - activationSlot should be valid blockchain slot
// - Feature should not conflict with other active features
//
// Postconditions:
// - Feature gate is marked as enabled
// - Activation slot is recorded for consensus tracking
//
// State Changes:
// - Modifies Features map entry for the gate
// === END ANALYSIS ===
func (f *Features) EnableFeature(gate FeatureGate, activationSlot uint64) {
	(*f)[gate] = FeatureActivationInfo{Enabled: true, ActivationSlot: activationSlot}
}

func (f *Features) DisableFeature(gate FeatureGate) {
	(*f)[gate] = FeatureActivationInfo{Enabled: false}
}

// === METHOD ANALYSIS ===
// Complexity Score: 3
// Risk Level: Medium
//
// Summary: Checks if a feature gate is currently active
//
// Preconditions:
// - gate should be valid FeatureGate
//
// Postconditions:
// - Returns true if feature is enabled, false otherwise
// - Returns false for non-existent features
//
// State Changes:
// - No state changes (read-only method)
// === END ANALYSIS ===
func (f *Features) IsActive(gate FeatureGate) bool {
	if info, found := (*f)[gate]; found {
		return info.Enabled
	} else {
		return false
	}
}

func (f *Features) ActivationSlot(gate FeatureGate) (uint64, bool) {
	if !f.IsActive(gate) {
		return 0, false
	}
	return (*f)[gate].ActivationSlot, true
}

func (f *Features) AllEnabled() []string {
	enabledFeatureStrs := make([]string, 0)
	for feat, enabled := range *f {
		if enabled.Enabled {
			enabledFeatureStrs = append(enabledFeatureStrs, fmt.Sprintf("feature %s (%s) enabled", feat.Name, feat.Address))
		}
	}
	return enabledFeatureStrs
}

func (f *Features) FullInflationFeaturesEnabled() []FeatureGate {
	var enabledFeatures []FeatureGate

	if f.IsActive(FullInflationVote) && f.IsActive(FullInflationEnable) {
		enabledFeatures = append(enabledFeatures, FullInflationEnable)
	}

	if f.IsActive(FullInflationDevnetAndTestnet) {
		enabledFeatures = append(enabledFeatures, FullInflationDevnetAndTestnet)
	}

	return enabledFeatures
}
