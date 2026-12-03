package futures

import "time"

// Only the explicitly configured manual TEST scope can opt out of a policy
// expiry. Heartbeat, capture and individual command deadlines still apply.
func (a TestOrderAccount) persistentAuthorizationAllowed() bool {
	if !a.AuthorizationPersistent || !a.AuthorizationExpiresAt.IsZero() ||
		!manualTestRoute(a.Source.Scope.Route) || a.CFFEX != nil || len(a.Markets) == 0 {
		return false
	}
	for _, p := range a.Markets {
		if !p.ManualTest || p.validate() != nil {
			return false
		}
	}
	return true
}

func (a TestOrderAccount) authorizationActive(now time.Time) bool {
	if a.AuthorizationPersistent {
		return a.persistentAuthorizationAllowed()
	}
	return now.Before(a.AuthorizationExpiresAt)
}

func (a TestOrderAccount) limitAuthorization(deadline time.Time) time.Time {
	if !a.persistentAuthorizationAllowed() && a.AuthorizationExpiresAt.Before(deadline) {
		return a.AuthorizationExpiresAt
	}
	return deadline
}
