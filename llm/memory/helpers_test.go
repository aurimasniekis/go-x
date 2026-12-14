package memory_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

func hexSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

type contextT = context.Context
