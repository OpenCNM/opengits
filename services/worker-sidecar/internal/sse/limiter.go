package sse

import (
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrTooManyPerUser = errors.New("too many concurrent SSE connections for this user")
	ErrTooManyPerIP   = errors.New("too many concurrent SSE connections from this IP")
	ErrTooManyGlobal  = errors.New("global SSE connection limit reached")
)

type ConnLimiter struct {
	mu          sync.Mutex
	maxPerUser  int
	maxPerIP    int
	maxGlobal   int
	userConns   map[string]int
	ipConns     map[string]int
	globalCount int64
}

func NewConnLimiter(maxPerUser, maxPerIP, maxGlobal int) *ConnLimiter {
	if maxPerUser <= 0 {
		maxPerUser = 10
	}
	if maxPerIP <= 0 {
		maxPerIP = 30
	}
	if maxGlobal <= 0 {
		maxGlobal = 2048
	}
	return &ConnLimiter{
		maxPerUser: maxPerUser,
		maxPerIP:   maxPerIP,
		maxGlobal:  maxGlobal,
		userConns:  make(map[string]int),
		ipConns:    make(map[string]int),
	}
}

var defaultLoopbackTrustedProxies = parseTrustedProxyCIDRS("127.0.0.0/8,::1/128")

// parseTrustedProxyCIDRS converts comma-separated CIDRs or single IPs into net.IPNet entries.
func parseTrustedProxyCIDRS(raw string) []*net.IPNet {
	var nets []*net.IPNet
	for _, token := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(token)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 128
			if v4 := ip.To4(); v4 != nil {
				ip = v4
				bits = 32
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, cidr, err := net.ParseCIDR(entry); err == nil {
			nets = append(nets, cidr)
		}
	}
	return nets
}

func isTrustedProxyIP(ipStr string, trustedNets []*net.IPNet) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, network := range trustedNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func resolveConfiguredTrustedProxies() []*net.IPNet {
	raw, ok := os.LookupEnv("TRUSTED_PROXY_CIDRS")
	if !ok {
		return defaultLoopbackTrustedProxies
	}
	return parseTrustedProxyCIDRS(raw)
}

func ExtractClientIP(r *http.Request) string {
	return ExtractClientIPWithTrustedProxies(r, resolveConfiguredTrustedProxies())
}

// ExtractClientIPWithTrustedProxies trusts forwarding headers only when the immediate peer belongs to trustedNets.
// By default it uses right-to-left X-Forwarded-For so non-Cloudflare proxies cannot be bypassed via spoofed CF-Connecting-IP/X-Real-IP headers.
// Set TRUSTED_CLIENT_IP_HEADER (e.g. "CF-Connecting-IP" or "X-Real-IP") only when the edge proxy strips/overwrites that header.
func ExtractClientIPWithTrustedProxies(r *http.Request, trustedNets []*net.IPNet) string {
	return ExtractClientIPWithOptions(r, trustedNets, strings.TrimSpace(os.Getenv("TRUSTED_CLIENT_IP_HEADER")))
}

func ExtractClientIPWithOptions(r *http.Request, trustedNets []*net.IPNet, trustedHeader string) string {
	if r == nil {
		return "unknown"
	}

	remoteIP := cleanIP(r.RemoteAddr)
	if remoteIP == "" {
		return "unknown"
	}
	if !isTrustedProxyIP(remoteIP, trustedNets) {
		return remoteIP
	}

	if trustedHeader != "" {
		if val := strings.TrimSpace(r.Header.Get(trustedHeader)); val != "" {
			if ip := cleanIP(val); ip != "" {
				return ip
			}
		}
	}

	// Walk right-to-left skipping trusted proxy hops so client-prepended XFF entries cannot spoof identity.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		var leftmostValid string
		for i := len(parts) - 1; i >= 0; i-- {
			if ip := cleanIP(parts[i]); ip != "" {
				leftmostValid = ip
				if !isTrustedProxyIP(ip, trustedNets) {
					return ip
				}
			}
		}
		if leftmostValid != "" {
			return leftmostValid
		}
	}

	return remoteIP
}

func cleanIP(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	raw = strings.TrimSpace(raw)

	if parsed := net.ParseIP(raw); parsed != nil {
		return parsed.String()
	}
	return ""
}

// Track authenticated connections by userId (avoiding shared-NAT lockouts) and anonymous by client IP.
func (l *ConnLimiter) Acquire(userId, ip string) (func(), error) {
	if l == nil {
		return func() {}, nil
	}

	if atomic.LoadInt64(&l.globalCount) >= int64(l.maxGlobal) {
		return nil, ErrTooManyGlobal
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.globalCount >= int64(l.maxGlobal) {
		return nil, ErrTooManyGlobal
	}

	if userId != "" {
		if l.userConns[userId] >= l.maxPerUser {
			return nil, ErrTooManyPerUser
		}
		l.userConns[userId]++
	} else {
		if ip == "" {
			ip = "unknown"
		}
		if l.ipConns[ip] >= l.maxPerIP {
			return nil, ErrTooManyPerIP
		}
		l.ipConns[ip]++
	}

	l.globalCount++

	var once sync.Once
	release := func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()

			l.globalCount--
			if l.globalCount < 0 {
				l.globalCount = 0
			}

			if userId != "" {
				l.userConns[userId]--
				if l.userConns[userId] <= 0 {
					// Delete zeroed entries immediately to prevent unbounded key growth.
					delete(l.userConns, userId)
				}
			} else {
				l.ipConns[ip]--
				if l.ipConns[ip] <= 0 {
					delete(l.ipConns, ip)
				}
			}
		})
	}

	return release, nil
}

func (l *ConnLimiter) UserCount(userId string) int {
	if l == nil || userId == "" {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.userConns[userId]
}

func (l *ConnLimiter) GlobalCount() int64 {
	if l == nil {
		return 0
	}
	return atomic.LoadInt64(&l.globalCount)
}
