package server

import (
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
)

// trustFunc reports whether the i-th address in the chain is a trusted proxy.
type trustFunc func(addr string, i int) bool

var namedRanges = map[string][]string{
	"linklocal":   {"169.254.0.0/16", "fe80::/10"},
	"loopback":    {"127.0.0.1/8", "::1/128"},
	"uniquelocal": {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"},
}

// compileTrust interprets Fastify's trustProxy option.
func compileTrust(v any) (trustFunc, error) {
	if !js.Truthy(v) {
		return nil, nil
	}
	var values []string
	switch x := v.(type) {
	case bool:
		return func(string, int) bool { return true }, nil
	case float64:
		return func(_ string, i int) bool { return float64(i) < x }, nil
	case string:
		for _, s := range strings.Split(x, ",") {
			values = append(values, js.Trim(s))
		}
	case []any:
		for _, s := range x {
			values = append(values, js.ToString(s))
		}
	default:
		return nil, errors.New("unsupported trust argument")
	}
	var expanded []string
	for _, s := range values {
		if r, ok := namedRanges[s]; ok {
			expanded = append(expanded, r...)
		} else {
			expanded = append(expanded, s)
		}
	}
	var nets []netip.Prefix
	for _, s := range expanded {
		host, bits, slash := s, "", false
		if i := strings.LastIndex(s, "/"); i >= 0 {
			host, bits, slash = s[:i], s[i+1:], true
		}
		ip, err := parseIP(host)
		if err != nil {
			return nil, errors.New("invalid IP address: " + host)
		}
		if !slash && ip.Is4In6() {
			ip = ip.Unmap()
		}
		n := ip.BitLen()
		if slash {
			if m, err := strconv.Atoi(bits); err == nil {
				n = m
			} else if mask, err := parseIP(bits); err == nil && ip.Is4() && mask.Is4() {
				n = maskBits(mask)
			} else {
				n = 0
			}
		}
		if n <= 0 || n > ip.BitLen() {
			return nil, errors.New("invalid range on address: " + s)
		}
		nets = append(nets, netip.PrefixFrom(ip.WithZone(""), n))
	}
	return func(addr string, _ int) bool {
		ip, err := parseIP(addr)
		if err != nil {
			return false
		}
		ip = ip.WithZone("")
		for _, p := range nets {
			a := ip
			switch {
			case p.Addr().Is4() && a.Is4In6():
				a = a.Unmap()
			case p.Addr().Is6() && a.Is4():
				a = netip.AddrFrom16(a.As16())
			}
			if p.Contains(a) {
				return true
			}
		}
		return false
	}, nil
}

var reIPv4Legacy = regexp.MustCompile(`(?i)^(0?[0-9]+|0x[a-f0-9]+)(\.(0?[0-9]+|0x[a-f0-9]+)){0,3}$`)

// parseIP accepts what ipaddr.js does, including one to four part IPv4 with
// octal and hexadecimal parts.
func parseIP(s string) (netip.Addr, error) {
	if !reIPv4Legacy.MatchString(s) {
		return netip.ParseAddr(s)
	}
	invalid := errors.New("invalid IP address")
	parts := strings.Split(s, ".")
	values := make([]uint64, len(parts))
	for i, p := range parts {
		base, digits := 10, p
		switch {
		case len(p) > 2 && (p[1] == 'x' || p[1] == 'X'):
			base, digits = 16, p[2:]
		case len(p) > 1 && p[0] == '0':
			base = 8
		}
		v, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, invalid
		}
		values[i] = v
	}
	// Every part but the last is one octet; the last fills the rest.
	var n uint64
	for i, v := range values {
		width := 8
		if i == len(values)-1 {
			width = 8 * (4 - i)
		}
		if v >= 1<<width {
			return netip.Addr{}, invalid
		}
		n = n<<width | v
	}
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), nil
}

func maskBits(mask netip.Addr) int {
	b := mask.As4()
	n, seenZero := 0, false
	for _, x := range b {
		for bit := 7; bit >= 0; bit-- {
			if x&(1<<bit) != 0 {
				if seenZero {
					return 0
				}
				n++
			} else {
				seenZero = true
			}
		}
	}
	return n
}

// forwarded splits X-Forwarded-For, nearest hop first.
func forwarded(header string) []string {
	var out []string
	end, start := len(header), len(header)
	for i := len(header) - 1; i >= 0; i-- {
		switch header[i] {
		case ' ':
			if start == end {
				start, end = i, i
			}
		case ',':
			if start != end {
				out = append(out, header[start:end])
			}
			start, end = i, i
		default:
			start = i
		}
	}
	if start != end {
		out = append(out, header[start:end])
	}
	return out
}
