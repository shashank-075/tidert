package quota

import "time"

func seedUser(r *Registry, userID, planID string, def *Definition) {
	now := time.Now()
	snap := r.currentPlans()
	var gen uint64
	if snap != nil {
		gen = snap.gen
	}
	e := &userEntry{hasRow: true, planID: planID, fetched: now}
	e.resolved.Store(&resolvedUserPlan{
		gen: gen,
		rec: userPlanRecord{UserID: userID, PlanID: planID, Effective: def, CachedAt: now},
	})
	e.lastUsed.Store(now.UnixNano())
	sh := r.userShard(userID)
	sh.mu.Lock()
	sh.users[userID] = e
	sh.mu.Unlock()
}
