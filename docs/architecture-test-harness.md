# Architecture test harness

Reusable test fixtures and their required use.

## Namespace repair seams (reusable test fixtures)

**Must use:** namespace-repair boundary tests use
`adminapi.SetPIDNamespaceReadersForTest` for the own-namespace reader and
inventory. Scanner tests use `SetPIDNamespaceProcRootForTest` with a fabricated
proc tree and `SetPIDNamespaceSelfUIDForTest` for other-user cases without
`chown`. These seams are in `internal/adminapi/pid_namespace_scan.go`;
production keeps their defaults. Each is process-wide: tests stay serial and
restore it through `t.Cleanup`. Do not invent another process inventory seam.
Check-only snapshot tests hold no source descriptor in the capture process;
use a child administrator when the parent retains a source connection.
