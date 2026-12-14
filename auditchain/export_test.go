package auditchain

// SetMaxQuery lowers the cap that stands in for MaxQueryLimit.
func SetMaxQuery(s *Store, n int) { s.maxQuery = n }

// SetPruneBatch sets how many events one Prune transaction deletes.
func SetPruneBatch(s *Store, n int64) { s.pruneBatch = n }
