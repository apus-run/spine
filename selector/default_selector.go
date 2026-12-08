package selector

import (
	"context"
	"maps"
	"sync/atomic"
)

var (
	_ Rebalancer = (*Default)(nil)
	_ Builder    = (*DefaultBuilder)(nil)
)

// Default is composite selector.
type Default struct {
	NodeBuilder WeightedNodeBuilder
	Balancer    Balancer

	nodes atomic.Pointer[[]WeightedNode]
}

// Select is select one node.
func (d *Default) Select(ctx context.Context, opts ...SelectOption) (selected Node, done DoneFunc, err error) {
	var (
		options    SelectOptions
		candidates []WeightedNode
	)
	ptr := d.nodes.Load()
	if ptr == nil || len(*ptr) == 0 {
		return nil, nil, ErrNoAvailable
	}
	nodes := *ptr
	for _, o := range opts {
		o(&options)
	}
	if len(options.NodeFilters) > 0 {
		newNodes := make([]Node, len(nodes))
		for i, wc := range nodes {
			newNodes[i] = wc
		}
		for _, filter := range options.NodeFilters {
			newNodes = filter(ctx, newNodes)
		}
		candidates = make([]WeightedNode, len(newNodes))
		for i, n := range newNodes {
			candidates[i] = n.(WeightedNode)
		}
	} else {
		candidates = nodes
	}

	if len(candidates) == 0 {
		return nil, nil, ErrNoAvailable
	}
	wn, done, err := d.Balancer.Pick(ctx, candidates)
	if err != nil {
		return nil, nil, err
	}
	p, ok := FromPeerContext(ctx)
	if ok {
		p.Node = wn.Raw()
	}
	return wn.Raw(), done, nil
}

// Apply updates the active node set while preserving existing WeightedNode
// instances (and their EWMA/P2C statistics) for unchanged nodes.
func (d *Default) Apply(nodes []Node) {
	var oldByAddr map[string]WeightedNode
	if prev := d.nodes.Load(); prev != nil && len(*prev) > 0 {
		oldByAddr = make(map[string]WeightedNode, len(*prev))
		for _, wn := range *prev {
			oldByAddr[wn.Address()] = wn
		}
	}
	weightedNodes := make([]WeightedNode, 0, len(nodes))
	for _, n := range nodes {
		if existing, ok := oldByAddr[n.Address()]; ok && sameNode(existing.Raw(), n) {
			weightedNodes = append(weightedNodes, existing)
			continue
		}
		weightedNodes = append(weightedNodes, d.NodeBuilder.Build(n))
	}
	d.nodes.Store(&weightedNodes)
}

func sameNode(a, b Node) bool {
	// Only DefaultNode is fully described by the fields below. Other Node
	// implementations may carry a new connection or other instance state.
	_, aDefault := a.(*DefaultNode)
	_, bDefault := b.(*DefaultNode)
	if !aDefault || !bDefault {
		return false
	}
	if a.Scheme() != b.Scheme() || a.ServiceName() != b.ServiceName() || a.Version() != b.Version() {
		return false
	}
	wa, wb := a.InitialWeight(), b.InitialWeight()
	if (wa == nil) != (wb == nil) || (wa != nil && *wa != *wb) {
		return false
	}
	return maps.Equal(a.Metadata(), b.Metadata())
}

// DefaultBuilder is de
type DefaultBuilder struct {
	Node     WeightedNodeBuilder
	Balancer BalancerBuilder
}

// Build create builder
func (db *DefaultBuilder) Build() Selector {
	return &Default{
		NodeBuilder: db.Node,
		Balancer:    db.Balancer.Build(),
	}
}
