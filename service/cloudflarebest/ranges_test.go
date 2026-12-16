package cloudflarebest

import (
	"math/rand/v2"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustPrefix(t *testing.T, line string) netip.Prefix {
	t.Helper()
	prefixes := mustPrefixes(t, line)
	return prefixes[0]
}

func TestExpandPrefixesIPv4(t *testing.T) {
	tests := []struct {
		line  string
		count int
	}{
		{"104.16.0.5/32", 1},
		{"104.16.0.0/24", 1},
		{"104.16.0.0/25", 1},
		{"104.16.0.0/22", 4},
		{"104.16.0.0/20", 16},
		{"172.64.229.0/24", 1},
		{"104.16.0.0/16", 256},
	}
	for _, test := range tests {
		t.Run(test.line, func(t *testing.T) {
			prefix := mustPrefix(t, test.line)
			candidates, err := expandPrefixes([]netip.Prefix{prefix}, rand.New(rand.NewPCG(1, 2)))
			require.NoError(t, err)
			require.Len(t, candidates, test.count)
			blocks := make(map[netip.Prefix]bool)
			for _, addr := range candidates {
				require.True(t, addr.Is4() && prefix.Contains(addr), "%s outside %s", addr, prefix)
				lastOctet := addr.As4()[3]
				// CloudflareSpeedTest never draws the top address of a block.
				require.NotEqual(t, byte(255), lastOctet)
				if prefix.Bits() == 25 {
					require.Less(t, lastOctet, byte(128))
				}
				blocks[netip.PrefixFrom(addr, 24)] = true
			}
			// One candidate per /24.
			require.Len(t, blocks, test.count)
		})
	}

	t.Run("single address", func(t *testing.T) {
		candidates, err := expandPrefixes([]netip.Prefix{mustPrefix(t, "104.16.0.5/32")}, rand.New(rand.NewPCG(3, 4)))
		require.NoError(t, err)
		require.Equal(t, []netip.Addr{netip.MustParseAddr("104.16.0.5")}, candidates)
	})
}

func TestExpandPrefixesIPv6(t *testing.T) {
	candidates, err := expandPrefixes([]netip.Prefix{mustPrefix(t, "2606:4700::1/128")}, rand.New(rand.NewPCG(1, 2)))
	require.NoError(t, err)
	require.Equal(t, []netip.Addr{netip.MustParseAddr("2606:4700::1")}, candidates)

	for _, line := range []string{"2606:4700::/32", "2a06:98c1:3100::/48", "2606:4700::/64"} {
		t.Run(line, func(t *testing.T) {
			prefix := mustPrefix(t, line)
			candidates, err := expandPrefixes([]netip.Prefix{prefix}, rand.New(rand.NewPCG(5, 6)))
			require.NoError(t, err)
			require.NotEmpty(t, candidates)
			for _, addr := range candidates {
				require.True(t, addr.Is6() && prefix.Contains(addr), "%s outside %s", addr, prefix)
			}
		})
	}
}

func TestExpandPrefixesIsSeeded(t *testing.T) {
	prefixes := mustPrefixes(t, "104.16.0.0/16")
	first, err := expandPrefixes(prefixes, rand.New(rand.NewPCG(7, 8)))
	require.NoError(t, err)
	second, err := expandPrefixes(prefixes, rand.New(rand.NewPCG(7, 8)))
	require.NoError(t, err)
	require.Equal(t, first, second)
}

func TestExpandPrefixesDeduplicatesAndCaps(t *testing.T) {
	prefixes := mustPrefixes(t, "104.16.0.5/32", "104.16.0.5/32")
	candidates, err := expandPrefixes(prefixes, rand.New(rand.NewPCG(1, 2)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)

	// 1.0.0.0/8 is exactly maxCandidates /24 blocks, one more /24 is too many.
	candidates, err = expandPrefixes(mustPrefixes(t, "1.0.0.0/8"), rand.New(rand.NewPCG(1, 2)))
	require.NoError(t, err)
	require.Len(t, candidates, maxCandidates)
	_, err = expandPrefixes(mustPrefixes(t, "1.0.0.0/7"), rand.New(rand.NewPCG(1, 2)))
	require.ErrorContains(t, err, "too many candidates")
}

func TestDefaultRanges(t *testing.T) {
	prefixes, err := parseRanges(nil)
	require.NoError(t, err)
	require.Len(t, prefixes, len(DefaultRanges))
	candidates, err := expandPrefixes(prefixes, rand.New(rand.NewPCG(1, 2)))
	require.NoError(t, err)
	// One per /24 of CloudflareSpeedTest's ip.txt.
	require.Len(t, candidates, 5955)
}

func TestParseRanges(t *testing.T) {
	prefixes, err := parseRanges([]string{
		" 104.16.0.0/12 ", "# comment", "", "172.64.0.5", "::ffff:162.158.0.0/120", "2606:4700::/32",
	})
	require.NoError(t, err)
	require.Equal(t, []netip.Prefix{
		netip.MustParsePrefix("104.16.0.0/12"),
		netip.MustParsePrefix("172.64.0.5/32"),
		netip.MustParsePrefix("162.158.0.0/24"),
		netip.MustParsePrefix("2606:4700::/32"),
	}, prefixes)

	for _, line := range []string{"example.com", "104.16.0.0/33", "fe80::1%eth0"} {
		_, err = parseRanges([]string{line})
		require.Error(t, err, line)
	}

	onlyComments, err := parseRanges([]string{"# only comments"})
	require.NoError(t, err)
	require.Empty(t, onlyComments)
}
