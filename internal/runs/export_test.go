package runs

import "time"

// SetRelatedTimeoutForTest sets the bound of the related-now match.
func (s *Service) SetRelatedTimeoutForTest(d time.Duration) { s.relTimeout = d }
