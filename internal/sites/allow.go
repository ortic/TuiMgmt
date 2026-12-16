package sites

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// MaxAllow is the most addresses a site's allow list takes.
const MaxAllow = 64

// ParseAllow reads addresses and networks (IPv4/IPv6, CIDR), separated by
// commas or spaces, into their canonical form without duplicates. Empty
// or "none" is an empty list.
func ParseAllow(v string) ([]string, error) {
	var out []string
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if strings.EqualFold(f, "none") {
			continue
		}
		var c string
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, fmt.Errorf("%q isn't an address or network (like 203.0.113.0/24)", f)
			}
			p = p.Masked()
			if p.Addr().Is4In6() {
				return nil, fmt.Errorf("%q: write IPv4 networks as a.b.c.d/n", f)
			}
			c = p.String()
		} else {
			a, err := netip.ParseAddr(f)
			if err != nil || a.Zone() != "" {
				return nil, fmt.Errorf("%q isn't an address or network (like 203.0.113.7)", f)
			}
			c = a.Unmap().String()
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if len(out) > MaxAllow {
		return nil, fmt.Errorf("at most %d addresses", MaxAllow)
	}
	return out, nil
}
