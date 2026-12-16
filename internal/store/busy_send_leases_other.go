//go:build !linux

package store

import "context"

// Cross-namespace leases are Linux-only. Other platforms keep their existing
// process-identity judgement and acquire no lease.
func takeBusySendHelperLease(dbPath, storeID, launchID string, issuer BusySendIssuer) error {
	return nil
}

func probeBusySendHelperLease(dbPath, storeID, launchID string, process BusySendLaunchProcess) BusySendLeaseState {
	return BusySendLeaseUnknown
}

func tombstoneBusySendHelperLease(ctx context.Context, dbPath, storeID, launchID string, process BusySendLaunchProcess) error {
	return nil
}

func (s *Store) gcBusySendHelperLeases(ctx context.Context, beforeIdentityCheck func(path string)) error {
	return nil
}
