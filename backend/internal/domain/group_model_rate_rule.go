package domain

// GroupModelRateRuleMode defines how a per-model rate rule overrides or adjusts
// the group/user base multiplier.
type GroupModelRateRuleMode string

const (
	// GroupModelRateModeFixed overrides the user/group base rate with Multiplier directly.
	GroupModelRateModeFixed GroupModelRateRuleMode = "fixed"
	// GroupModelRateModeScale multiplies the user/group base rate by Multiplier.
	GroupModelRateModeScale GroupModelRateRuleMode = "scale"
)

// GroupModelRateRule defines a per-model rate rule within a group.
type GroupModelRateRule struct {
	Models     []string               `json:"models"`
	Mode       GroupModelRateRuleMode `json:"mode"`
	Multiplier float64                `json:"multiplier"`
}
