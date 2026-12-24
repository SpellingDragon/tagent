// Package agent is the runtime's event scheduling and single model decision
// layer: it drives the events of one invocation with the binding generation that
// state lent it, admits a sub-agent call as a task, and closes an agent by real
// obligation settlement.
//
// The package owns no state of its own. A decision borrows one generation of the
// state binding and keeps it for the whole decision, and the task layer keeps the
// obligations of every call the agent admitted. The execution face is a port the
// composition root wires; the loop, the delegation ledger and the close gate are
// the behaviour behind it.
package agent
