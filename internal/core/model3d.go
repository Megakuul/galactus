package core

// KindModel3D is the paid service that turns pictures into 3D models. Like a
// cluster it is owned and shared by nobody: only administrators and
// maintainers may spend its credit.
const KindModel3D = "model3d"

// Models3DStatus is what the console shows of that service. Money is in US
// cents.
type Models3DStatus struct {
	Service string `json:"service"`
	KeySet  bool   `json:"key_set"`
	// LimitCents is what sessions may spend in a calendar month (UTC),
	// SpentCents what they have.
	LimitCents int `json:"limit_cents"`
	SpentCents int `json:"spent_cents"`
	// PriceCents is what a model costs at the usual quality.
	PriceCents int `json:"price_cents"`
	// BalanceCents is the prepaid credit left, nil when it is not known; then
	// Error may say why.
	BalanceCents *int    `json:"balance_cents"`
	Error        *string `json:"error"`
}
