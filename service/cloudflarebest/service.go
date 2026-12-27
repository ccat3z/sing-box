package cloudflarebest

import (
	"context"

	"github.com/sagernet/sing-box/adapter"
	boxService "github.com/sagernet/sing-box/adapter/service"
	"github.com/sagernet/sing-box/common/dialer"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"
)

func RegisterService(registry *boxService.Registry) {
	boxService.Register[option.CloudflareBestServiceOptions](registry, C.TypeCloudflareBest, NewService)
}

var (
	_ adapter.Lifecycle               = (*Service)(nil)
	_ adapter.InterfaceUpdateListener = (*Service)(nil)
)

// Service runs the cloudflare-best speed test. Every `cloudflare-best` outbound
// takes its best IP from this one service, so they all redirect to the same IP.
type Service struct {
	boxService.Adapter
	ctx    context.Context
	dialer N.Dialer
	tester *Tester
}

func NewService(ctx context.Context, logger log.ContextLogger, tag string, options option.CloudflareBestServiceOptions) (adapter.Service, error) {
	// Before anything is built or published: a second service would otherwise
	// replace the first one on the context while the first one keeps running.
	if service.FromContext[*Service](ctx) != nil {
		return nil, E.New("multiple cloudflare-best services are not supported")
	}
	if options.TCPFastOpen {
		return nil, E.New("`tcp_fast_open` is not supported in cloudflare-best context")
	}
	config, prefixes, err := NewTesterOptions(&options)
	if err != nil {
		return nil, err
	}
	// The probes leave the device the way this service's dial fields say, like
	// a direct outbound's connections do. With `detour` they are that
	// outbound's connections instead.
	probeDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:        ctx,
		Options:        options.DialerOptions,
		RemoteIsDomain: true,
		DirectOutbound: true,
	})
	if err != nil {
		return nil, err
	}
	// The best IP is kept per Wi-Fi, so the network manager has to read the
	// Wi-Fi state for this service, as for a rule needing it: the apps ask for
	// the location permission when it does.
	network := service.FromContext[adapter.NetworkManager](ctx)
	if network != nil {
		network.RequireWIFIState()
	}
	newService := &Service{
		Adapter: boxService.NewAdapter(C.TypeCloudflareBest, tag),
		ctx:     ctx,
		dialer:  probeDialer,
		tester:  NewTester(ctx, logger, probeDialer, config, prefixes, service.FromContext[pause.Manager](ctx), network),
	}
	service.MustRegister[*Service](ctx, newService)
	return newService, nil
}

func (s *Service) Start(stage adapter.StartStage) error {
	switch stage {
	case adapter.StartStateInitialize:
		// The cache file opens just before this stage, and the outbounds start
		// after it: the saved best IP is there for the first connection.
		s.tester.Load(service.FromContext[adapter.CacheFile](s.ctx))
	case adapter.StartStateStart:
		// As for the DNS transports: fail the start on a detour that cannot be
		// used, instead of at the first probe.
		return dialer.InitializeDetour(s.dialer)
	case adapter.StartStateStarted:
		// The last stage. Every outbound and endpoint has passed all of theirs
		// before the services get it, so the probes can go out now, and only now.
		s.tester.Start()
	}
	return nil
}

func (s *Service) InterfaceUpdated(context.Context) {
	s.tester.InterfaceUpdated()
}

func (s *Service) Close() error {
	return s.tester.Close()
}

// Tester is the shared speed test; it is what the cloudflare-best outbounds dial through.
func (s *Service) Tester() *Tester {
	return s.tester
}
