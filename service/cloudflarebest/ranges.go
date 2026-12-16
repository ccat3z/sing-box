package cloudflarebest

import (
	"encoding/binary"
	"math/rand/v2"
	"net/netip"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// DefaultRanges is CloudflareSpeedTest's ip.txt: the Cloudflare IPv4 ranges it
// tests when no -f / -ip is given.
var DefaultRanges = []string{
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/12",
	"172.64.0.0/17",
	"172.64.128.0/18",
	"172.64.192.0/19",
	"172.64.224.0/22",
	"172.64.229.0/24",
	"172.64.230.0/23",
	"172.64.232.0/21",
	"172.64.240.0/21",
	"172.64.248.0/21",
	"172.65.0.0/16",
	"172.66.0.0/16",
	"172.67.0.0/16",
	"131.0.72.0/22",
}

// maxCandidates bounds one round's candidate pool; the default ranges give 5,955.
const maxCandidates = 1 << 16

// parseRanges turns CIDRs and bare IPs into prefixes. An empty list means DefaultRanges.
func parseRanges(lines []string) ([]netip.Prefix, error) {
	if len(lines) == 0 {
		lines = DefaultRanges
	}
	prefixes := make([]netip.Prefix, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if prefix, err := netip.ParsePrefix(line); err == nil {
			addr, bits := prefix.Addr(), prefix.Bits()
			if addr.Is4In6() {
				addr, bits = addr.Unmap(), bits-96
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr.Unmap(), bits).Masked())
			continue
		}
		addr, err := netip.ParseAddr(line)
		if err != nil {
			return nil, E.Cause(err, "invalid range")
		}
		if addr.Zone() != "" {
			return nil, E.New("invalid range: ", line)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

// expandPrefixes draws the candidates of one round the way CloudflareSpeedTest
// does: for IPv4 one random address per contained /24 (a /24 or narrower gives
// one, a /32 gives itself), for IPv6 a random walk forward through the prefix
// until it leaves it. Every round draws again, so the pool differs per round.
func expandPrefixes(prefixes []netip.Prefix, rng *rand.Rand) ([]netip.Addr, error) {
	candidates := make([]netip.Addr, 0, len(prefixes))
	seen := make(map[netip.Addr]struct{})
	for _, prefix := range prefixes {
		for addr := range iteratePrefix(prefix, rng) {
			if _, exists := seen[addr]; exists {
				continue
			}
			if len(candidates) == maxCandidates {
				return nil, E.New("too many candidates: more than ", maxCandidates)
			}
			seen[addr] = struct{}{}
			candidates = append(candidates, addr)
		}
	}
	return candidates, nil
}

func iteratePrefix(prefix netip.Prefix, rng *rand.Rand) func(yield func(netip.Addr) bool) {
	return func(yield func(netip.Addr) bool) {
		if prefix.Addr().Is4() {
			if prefix.Bits() == 32 {
				yield(prefix.Addr())
				return
			}
			// CloudflareSpeedTest's chooseIPv4: step /24 by /24 and randomize the
			// last octet; a prefix narrower than /24 has a single step. The top
			// address of the block (its broadcast for /24) is never drawn.
			hosts := uint64(1)<<uint(32-prefix.Bits()) - 1
			if hosts > 255 {
				hosts = 255
			}
			base4 := prefix.Addr().As4()
			base := uint64(binary.BigEndian.Uint32(base4[:]))
			for block := base; block < base+1<<uint(32-prefix.Bits()); block += 256 {
				var address [4]byte
				binary.BigEndian.PutUint32(address[:], uint32(block+uint64(rng.IntN(int(hosts)))))
				if !yield(netip.AddrFrom4(address)) {
					return
				}
			}
			return
		}
		if prefix.Bits() == 128 {
			yield(prefix.Addr())
			return
		}
		// CloudflareSpeedTest's chooseIPv6: randomize the last two bytes, then
		// walk forward by a random amount in a lower byte (carrying upward on
		// overflow) until the address leaves the prefix.
		first := prefix.Addr().As16()
		for prefix.Contains(netip.AddrFrom16(first)) {
			first[15] = byte(rng.IntN(255))
			first[14] = byte(rng.IntN(255))
			if !yield(netip.AddrFrom16(first)) {
				return
			}
			for i := 13; i >= 0; i-- {
				previous := first[i]
				first[i] += byte(rng.IntN(255))
				if first[i] >= previous {
					break
				}
			}
		}
	}
}
