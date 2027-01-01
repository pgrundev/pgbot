package history

import "github.com/pgrundev/pgbot/internal/timeline"

// The blocking trees of a report. Package timeline builds them.
type (
	Session    = timeline.Session
	BlockNode  = timeline.BlockNode
	BlockChain = timeline.BlockChain
)

// Chains is timeline.Chains.
var Chains = timeline.Chains
