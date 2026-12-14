package auditchain

// SetPruneBatch sets how many events one Prune transaction deletes.
func SetPruneBatch(s *Store, n int64) { s.pruneBatch = n }
