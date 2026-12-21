// Package ledger is the lightweight durable fact storage engine of the memory
// axis: one append-only frame log and one atomic checkpoint file per Scope,
// written under an exclusive root write lock and served through the seven-method
// FactStore contract of api/durable.
//
// A Scope owns one directory under the storage root — framework for the
// framework range and sessions/<agent>/<session> for one complete address —
// holding active.log for committed fact frames and checkpoint.json for the
// derived checkpoint snapshot. Each frame carries its compact header inline
// with its body and a CRC32C checksum, so a scope scan filters headers without
// keeping bodies and corrupt frames fail closed with durable.ErrArchiveCorrupt.
// The package also carries the pure value type OriginalRef and the in-memory
// MemoryFactStore over the same contract.
package ledger
