package billingdb

import "context"

type OrphanSubscription struct {
	Kind           string
	UserID         string
	CustomerID     string
	SubscriptionID string
}

func (p Store) ExistingUserIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if !p.SharedUsers {
		for _, id := range ids {
			out[id] = true
		}
		return out, nil
	}
	rows, err := p.Query(ctx, `SELECT id FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (p Store) OrphanSubscriptions(ctx context.Context) ([]OrphanSubscription, error) {
	if !p.SharedUsers {
		return nil, nil
	}
	rows, err := p.Query(ctx, `
		SELECT 'plan', c.user_id, c.stripe_customer_id, c.stripe_subscription_id
		FROM gateway_stripe_customers c
		WHERE c.stripe_subscription_id IS NOT NULL AND c.stripe_subscription_id <> ''
		  AND COALESCE(c.subscription_status, '') NOT IN ('canceled', 'incomplete_expired')
		  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = c.user_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrphanSubscription
	for rows.Next() {
		var o OrphanSubscription
		if err := rows.Scan(&o.Kind, &o.UserID, &o.CustomerID, &o.SubscriptionID); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
