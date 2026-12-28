package server

import "time"

func (s *Server) autoRefresh() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	lastAttempts := map[string]time.Time{}
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}

		snapshot := s.core.Snapshot()
		interval := time.Duration(snapshot.Settings.RefreshEvery) * time.Hour
		if interval == 0 {
			continue
		}
		nextAttempts := map[string]time.Time{}
		var ids []string
		for _, sub := range snapshot.Subscriptions {
			if !sub.Refreshable || time.Since(sub.UpdatedAt) < interval {
				continue
			}
			lastAttempt := lastAttempts[sub.SubscriptionID]
			if time.Since(lastAttempt) >= 15*time.Minute {
				lastAttempt = time.Now()
				ids = append(ids, sub.SubscriptionID)
			}
			nextAttempts[sub.SubscriptionID] = lastAttempt
		}
		lastAttempts = nextAttempts
		if len(ids) > 0 {
			_ = s.core.RefreshSubscriptions(s.ctx, ids...)
		}
	}
}
