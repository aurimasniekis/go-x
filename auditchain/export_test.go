package auditchain

// SetMaxQuery lowers the cap that stands in for MaxQueryLimit.
func SetMaxQuery(s *Store, n int) { s.maxQuery = n }

// SetMaxList lowers the cap that stands in for MaxListLimit.
func SetMaxList(s *Store, n int) { s.listMax = n }

// SetDefaultQuery sets the limit Query uses when Filter.Limit is unset.
func SetDefaultQuery(s *Store, n int) { s.defQuery = n }

// SetPruneBatch sets how many events one Prune transaction deletes.
func SetPruneBatch(s *Store, n int64) { s.pruneBatch = n }
