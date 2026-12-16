package main

import (
	"context"
	"testing"

	"github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/experimental/deprecated"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/service"

	"github.com/stretchr/testify/require"
)

func newTestBox(t *testing.T, config string) (error, func()) {
	t.Helper()
	ctx := include.Context(service.ContextWith[deprecated.Manager](context.Background(), deprecated.NewStderrManager(log.StdLogger())))
	options, err := json.UnmarshalExtendedContext[option.Options](ctx, []byte(config))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(service.ExtendContext(ctx))
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	return err, func() {
		if instance != nil {
			instance.Close()
		}
		cancel()
	}
}

func TestCloudflareBestDecode(t *testing.T) {
	err, closeBox := newTestBox(t, `{
		"services": [
			{"type": "cloudflare-best", "detour": "direct", "ranges": "104.16.0.0/12", "threads": 50}
		],
		"outbounds": [
			{"type": "cloudflare-best", "tag": "cf-a"},
			{"type": "cloudflare-best", "tag": "cf-b", "bind_interface": "wlan0"},
			{"type": "direct", "tag": "direct"}
		],
		"route": {"final": "cf-a"}
	}`)
	require.NoError(t, err, "one service serves any number of outbounds")
	closeBox()

	// The service is required: there is no implicit default speed test.
	err, closeBox = newTestBox(t, `{
		"outbounds": [{"type": "cloudflare-best", "tag": "cf-best"}]
	}`)
	require.ErrorContains(t, err, "cloudflare-best outbound requires a cloudflare-best service")
	closeBox()

	err, closeBox = newTestBox(t, `{
		"services": [
			{"type": "cloudflare-best"},
			{"type": "cloudflare-best"}
		]
	}`)
	require.ErrorContains(t, err, "multiple cloudflare-best services are not supported")
	closeBox()
}

func TestCloudflareBestServiceUnknownField(t *testing.T) {
	_, err := json.UnmarshalExtendedContext[option.Options](include.Context(context.Background()), []byte(`{
		"services": [{"type": "cloudflare-best", "thread": 50}]
	}`))
	require.ErrorContains(t, err, "unknown field")
}
