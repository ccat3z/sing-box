package cloudflarebest

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	cfbest "github.com/sagernet/sing-box/service/cloudflarebest"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

func RegisterOutbound(registry *outbound.Registry) {
	outbound.Register[option.CloudflareBestOutboundOptions](registry, C.TypeCloudflareBest, NewOutbound)
}

var (
	_ N.ParallelDialer                 = (*Outbound)(nil)
	_ dialer.ParallelNetworkDialer     = (*Outbound)(nil)
	_ adapter.CloudflareBestController = (*Outbound)(nil)
)

// Outbound sends TCP :443 to the best Cloudflare edge IP found by the
// cloudflare-best service and behaves like direct for everything else. Every
// outbound of this type shares that one speed test, so they share the best IP.
type Outbound struct {
	outbound.Adapter
	logger        log.ContextLogger
	dialer        dialer.ParallelInterfaceDialer
	tester        *cfbest.Tester
	fallbackDelay time.Duration
}

func NewOutbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.CloudflareBestOutboundOptions) (adapter.Outbound, error) {
	// The service is built before the outbounds, and it is required: there is
	// no implicit default speed test.
	speedTest := service.FromContext[*cfbest.Service](ctx)
	if speedTest == nil {
		return nil, E.New("cloudflare-best outbound requires a cloudflare-best service")
	}
	options.UDPFragmentDefault = true
	if options.Detour != "" {
		return nil, E.New("`detour` is not supported in cloudflare-best context")
	}
	outboundDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:        ctx,
		Options:        options.DialerOptions,
		RemoteIsDomain: true,
		DirectOutbound: true,
	})
	if err != nil {
		return nil, err
	}
	parallelDialer, isParallel := outboundDialer.(dialer.ParallelInterfaceDialer)
	if !isParallel {
		return nil, E.New("unsupported dialer for cloudflare-best")
	}
	return &Outbound{
		Adapter:       outbound.NewAdapterWithDialerOptions(C.TypeCloudflareBest, tag, []string{N.NetworkTCP, N.NetworkUDP}, options.DialerOptions),
		logger:        logger,
		dialer:        parallelDialer,
		tester:        speedTest.Tester(),
		fallbackDelay: time.Duration(options.FallbackDelay),
	}, nil
}

func (o *Outbound) Status() adapter.CloudflareBestStatus {
	status := o.tester.Status()
	status.Tag = o.Tag()
	return status
}

// Refresh starts a speed test round; it is the shared one, so it serves every
// outbound of this type.
func (o *Outbound) Refresh() bool {
	return o.tester.Refresh()
}

// Stop cancels the shared speed test's round; what was selected stays.
func (o *Outbound) Stop() bool {
	return o.tester.Stop()
}

func (o *Outbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	network = N.NetworkName(network)
	sel := o.bestFor(network, destination)
	ctx = o.prepareContext(ctx, network, destination, sel)
	if sel != nil {
		return o.dialBest(ctx, network, destination, sel)
	}
	return o.dialer.DialContext(ctx, network, destination)
}

func (o *Outbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	o.tester.Touch()
	ctx, metadata := adapter.ExtendContext(ctx)
	metadata.Outbound = o.Tag()
	metadata.Destination = destination
	o.logger.InfoContext(ctx, "outbound packet connection")
	return o.dialer.ListenPacket(ctx, destination)
}

func (o *Outbound) DialParallel(ctx context.Context, network string, destination M.Socksaddr, destinationAddresses []netip.Addr) (net.Conn, error) {
	return o.dialParallel(ctx, network, destination, destinationAddresses, nil, nil, nil, o.fallbackDelay)
}

func (o *Outbound) DialParallelNetwork(ctx context.Context, network string, destination M.Socksaddr, destinationAddresses []netip.Addr, networkStrategy *C.NetworkStrategy, networkType []C.InterfaceType, fallbackNetworkType []C.InterfaceType, fallbackDelay time.Duration) (net.Conn, error) {
	return o.dialParallel(ctx, network, destination, destinationAddresses, networkStrategy, networkType, fallbackNetworkType, fallbackDelay)
}

func (o *Outbound) dialParallel(ctx context.Context, network string, destination M.Socksaddr, destinationAddresses []netip.Addr, networkStrategy *C.NetworkStrategy, networkType []C.InterfaceType, fallbackNetworkType []C.InterfaceType, fallbackDelay time.Duration) (net.Conn, error) {
	network = N.NetworkName(network)
	sel := o.bestFor(network, destination)
	ctx = o.prepareContext(ctx, network, destination, sel)
	if sel != nil {
		return o.dialBest(ctx, network, destination, sel)
	}
	return dialer.DialParallelNetwork(ctx, o.dialer, network, destination, destinationAddresses, len(destinationAddresses) > 0 && destinationAddresses[0].Is6(), networkStrategy, networkType, fallbackNetworkType, fallbackDelay)
}

func (o *Outbound) ListenSerialNetworkPacket(ctx context.Context, destination M.Socksaddr, destinationAddresses []netip.Addr, networkStrategy *C.NetworkStrategy, networkType []C.InterfaceType, fallbackNetworkType []C.InterfaceType, fallbackDelay time.Duration) (net.PacketConn, netip.Addr, error) {
	o.tester.Touch()
	ctx, metadata := adapter.ExtendContext(ctx)
	metadata.Outbound = o.Tag()
	metadata.Destination = destination
	o.logger.InfoContext(ctx, "outbound packet connection")
	return dialer.ListenSerialNetworkPacket(ctx, o.dialer, destination, destinationAddresses, networkStrategy, networkType, fallbackNetworkType, fallbackDelay)
}

// prepareContext is what direct does before a dial, plus marking the outbound
// as in use. metadata.Destination stays the original destination, so the
// connection tracker shows the site rather than the best IP.
func (o *Outbound) prepareContext(ctx context.Context, network string, destination M.Socksaddr, sel *cfbest.Selection) context.Context {
	o.tester.Touch()
	ctx, metadata := adapter.ExtendContext(ctx)
	metadata.Outbound = o.Tag()
	metadata.Destination = destination
	switch network {
	case N.NetworkTCP:
		if sel != nil {
			o.logger.InfoContext(ctx, "outbound connection to ", destination, " via best ip ", sel.Addr)
		} else {
			o.logger.InfoContext(ctx, "outbound connection to ", destination)
		}
	case N.NetworkUDP:
		o.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	}
	return ctx
}

// bestFor returns the selection destination is redirected to, or nil.
func (o *Outbound) bestFor(network string, destination M.Socksaddr) *cfbest.Selection {
	if network != N.NetworkTCP || destination.Port != cfbest.RewritePort {
		return nil
	}
	return o.tester.Best()
}

func (o *Outbound) dialBest(ctx context.Context, network string, destination M.Socksaddr, sel *cfbest.Selection) (net.Conn, error) {
	conn, err := o.dialer.DialContext(ctx, network, M.SocksaddrFrom(sel.Addr, cfbest.RewritePort))
	if err == nil {
		o.tester.RecordSuccess(sel)
		return conn, nil
	}
	if ctx.Err() != nil {
		// The client went away; that says nothing about the best IP.
		return nil, err
	}
	o.logger.DebugContext(ctx, "best ip ", sel.Addr, " unavailable: ", err, ", falling back to ", destination)
	o.tester.RecordFailure(sel)
	return o.dialer.DialContext(ctx, network, destination)
}
