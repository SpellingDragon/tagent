// Package ledger is the single-layer durable fact storage engine of the memory
// axis: one compact frame log per Scope, written under an exclusive root write
// lock and read back through the six FactStore roles of api/durable.
//
// A Scope owns one directory under the storage root — framework for the
// framework range and sessions/<agent>/<session> for one complete address — and
// that directory holds active.log beside the append-only history.log older
// frames move to. Each frame carries its compact header inline with its body
// and a CRC32C checksum, so a scope scan filters headers without reading bodies
// and a byte-range read seeks straight into the body. The package also carries
// the pure value type OriginalRef and the in-memory MemoryFactStore over the
// same contract.
package ledger
