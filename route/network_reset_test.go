package route

import (
	"context"
	"testing"

	"github.com/sagernet/sing-box/adapter"

	"github.com/stretchr/testify/require"
)

// The fakes embed the interface ResetNetwork sees and implement only what it
// calls: the list getters, and InterfaceUpdated where the real one would.

type (
	resetTestEndpoints struct {
		adapter.EndpointManager
		endpoints []adapter.Endpoint
	}
	resetTestInbounds struct {
		adapter.InboundManager
		inbounds []adapter.Inbound
	}
	resetTestOutbounds struct {
		adapter.OutboundManager
		outbounds []adapter.Outbound
	}
	resetTestServices struct {
		adapter.ServiceManager
		services []adapter.Service
	}
	resetTestRouter struct {
		adapter.Router
		resets int
	}

	// resetTestListener stands for an endpoint, inbound, outbound or service
	// that is told about network changes.
	resetTestEndpoint struct {
		adapter.Endpoint
		updates *int
	}
	resetTestInbound struct {
		adapter.Inbound
		updates *int
	}
	resetTestOutbound struct {
		adapter.Outbound
		updates *int
	}
	resetTestService struct {
		adapter.Service
		updates *int
	}
	// resetTestPlainService is a service ResetNetwork must leave alone.
	resetTestPlainService struct {
		adapter.Service
	}
)

func (m *resetTestEndpoints) Endpoints() []adapter.Endpoint { return m.endpoints }
func (m *resetTestInbounds) Inbounds() []adapter.Inbound    { return m.inbounds }
func (m *resetTestOutbounds) Outbounds() []adapter.Outbound { return m.outbounds }
func (m *resetTestServices) Services() []adapter.Service    { return m.services }
func (r *resetTestRouter) ResetNetwork()                    { r.resets++ }

func (l *resetTestEndpoint) InterfaceUpdated(context.Context) { *l.updates++ }
func (l *resetTestInbound) InterfaceUpdated(context.Context)  { *l.updates++ }
func (l *resetTestOutbound) InterfaceUpdated(context.Context) { *l.updates++ }
func (l *resetTestService) InterfaceUpdated(context.Context)  { *l.updates++ }

func TestResetNetworkNotifiesServices(t *testing.T) {
	var endpoint, inbound, outbound, speedTest int
	router := &resetTestRouter{}
	manager := &NetworkManager{
		router:   router,
		endpoint: &resetTestEndpoints{endpoints: []adapter.Endpoint{&resetTestEndpoint{updates: &endpoint}}},
		inbound:  &resetTestInbounds{inbounds: []adapter.Inbound{&resetTestInbound{updates: &inbound}}},
		outbound: &resetTestOutbounds{outbounds: []adapter.Outbound{&resetTestOutbound{updates: &outbound}}},
		// The cloudflare-best speed test keeps its own probe connections.
		serviceManager: &resetTestServices{services: []adapter.Service{
			&resetTestService{updates: &speedTest},
			&resetTestPlainService{},
		}},
	}

	manager.ResetNetwork(context.Background())

	require.Equal(t, 1, endpoint)
	require.Equal(t, 1, inbound)
	require.Equal(t, 1, outbound)
	require.Equal(t, 1, speedTest, "a service listening for interface updates gets them, like an outbound")
	require.Equal(t, 1, router.resets, "the router is reset too")
}

func TestResetNetworkWithoutServiceManager(t *testing.T) {
	// A network manager built where no service manager is registered.
	var outbound int
	manager := &NetworkManager{
		router:   &resetTestRouter{},
		endpoint: &resetTestEndpoints{},
		inbound:  &resetTestInbounds{},
		outbound: &resetTestOutbounds{outbounds: []adapter.Outbound{&resetTestOutbound{updates: &outbound}}},
	}
	require.NotPanics(t, func() { manager.ResetNetwork(context.Background()) })
	require.Equal(t, 1, outbound)
}

func TestRequireWIFIState(t *testing.T) {
	manager := &NetworkManager{}
	require.False(t, manager.NeedWIFIState())
	manager.RequireWIFIState()
	require.True(t, manager.NeedWIFIState(), "what the apps ask before they request the location permission")
}
