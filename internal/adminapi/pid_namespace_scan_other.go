//go:build !linux

package adminapi

import "context"

func scanPIDNamespace(ctx context.Context, namespace string) (PIDNamespaceScan, error) {
	return PIDNamespaceScan{}, &PIDNamespaceForgetRefusal{Reason: "unsupported_platform"}
}
