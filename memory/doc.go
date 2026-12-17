// Package memory is the runtime's durable original-text layer: it names one
// stored original and the reference metadata that scopes it, encodes the event
// body the single-layer FactStore carries, and keeps the ordered query
// projection and the unconfirmed-delivery replay beside them.
//
// The package speaks the fact vocabulary of the event package and nothing above
// it, so the durable side cannot be reversed into the intelligent or governing
// side. The storage unit itself lives in memory/ledger and the replay unit in
// memory/replay; this package keeps the read face (queries), the projection and
// the assembly seam over them.
package memory
