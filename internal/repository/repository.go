package repository

import "context"

// HealthChecker verifies connectivity to the backing data store.
type HealthChecker interface {
	Ping(ctx context.Context) error
}
