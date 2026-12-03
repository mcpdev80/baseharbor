package application

import "time"

// These budgets apply to CLI application-status collection only. Other
// operations retain their own budgets even when the current durations match.
const (
	OverallTimeout           = 120 * time.Second
	RequiredSecretTimeout    = 40 * time.Second
	ManagementServiceTimeout = 30 * time.Second
	PostgresStatusTimeout    = 15 * time.Second
	FastServiceTimeout       = 10 * time.Second
)
