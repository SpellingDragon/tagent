package durableexample // import "github.com/SpellingDragon/tagent/examples/contract/api_durable"

Package durableexample holds the canonical example of the durable fact
surface every fact ledger is written through and replayed from: the minimal
implementation beside the Example function that drives it.

FUNCTIONS

func ExampleFactLog()
    ExampleFactLog stages two keys of one session, reads one back by its own
    key, scans them all in full and completes the barrier before anything is
    reported durable. The range each write belongs to is the caller's statement,
    so a fact of the framework's global fold is staged under durable.Framework()
    instead.

