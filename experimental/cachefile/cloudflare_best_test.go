package cachefile

import (
	"context"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/service/filemanager"

	"github.com/stretchr/testify/require"
)

func openCacheFile(t *testing.T, ctx context.Context, options option.CacheFileOptions) *CacheFile {
	t.Helper()
	cacheFile := New(ctx, logger.NOP(), options)
	require.NoError(t, cacheFile.Start(adapter.StartStateInitialize))
	t.Cleanup(func() {
		cacheFile.Close()
	})
	return cacheFile
}

func requireSameSelection(t *testing.T, expected, loaded *adapter.CloudflareBestSelection) {
	t.Helper()
	require.NotNil(t, loaded)
	require.Equal(t, expected.Addr, loaded.Addr)
	require.Equal(t, expected.Delay, loaded.Delay)
	require.Equal(t, expected.Speed, loaded.Speed)
	require.Equal(t, expected.Colo, loaded.Colo)
	require.True(t, expected.Time.Equal(loaded.Time), "time: %v != %v", expected.Time, loaded.Time)
}

func TestCloudflareBestSelection(t *testing.T) {
	dir := t.TempDir()
	ctx := filemanager.WithDefault(context.Background(), dir, "", os.Getuid(), os.Getgid())
	saved := &adapter.CloudflareBestSelection{
		Addr:  netip.MustParseAddr("104.16.0.7"),
		Delay: 42 * time.Millisecond,
		Speed: 8.5,
		Colo:  "SJC",
		Time:  time.Now().Add(-time.Hour),
	}

	cacheFile := openCacheFile(t, ctx, option.CacheFileOptions{})
	require.Nil(t, cacheFile.LoadCloudflareBest("cf-best"))

	require.NoError(t, cacheFile.StoreCloudflareBest("cf-best", saved))
	requireSameSelection(t, saved, cacheFile.LoadCloudflareBest("cf-best"))

	// Reopening sweeps the buckets that are not allow-listed: the selection must survive.
	require.NoError(t, cacheFile.Close())
	cacheFile = openCacheFile(t, ctx, option.CacheFileOptions{})
	requireSameSelection(t, saved, cacheFile.LoadCloudflareBest("cf-best"))

	require.NoError(t, cacheFile.DeleteCloudflareBest("cf-best"))
	require.Nil(t, cacheFile.LoadCloudflareBest("cf-best"))

	// bbolt allows one writer per file, as in a running box.
	require.NoError(t, cacheFile.Close())

	// A cache id keeps its own selections.
	named := openCacheFile(t, ctx, option.CacheFileOptions{CacheID: "work"})
	require.Nil(t, named.LoadCloudflareBest("cf-best"))
	require.NoError(t, named.StoreCloudflareBest("cf-best", saved))
	requireSameSelection(t, saved, named.LoadCloudflareBest("cf-best"))

	// No tag: nothing to key on, and no empty bbolt key.
	require.Nil(t, named.LoadCloudflareBest(""))
	require.NoError(t, named.StoreCloudflareBest("", saved))
	require.NoError(t, named.DeleteCloudflareBest(""))
}
