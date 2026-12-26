package utils

import "time"

const (
	BaseTTLPeriod  = time.Hour * 24 * 7 * 4 * 6 // 6 months
	BaseTTLSeconds = int(BaseTTLPeriod / time.Second)

	MinLength = 3
	MaxLength = 64
)
