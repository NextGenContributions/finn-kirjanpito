package websearch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

type IPResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

func validateScrapeURL(ctx context.Context, raw string, resolver IPResolver) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Port() != "" && u.Port() != "443") {
		return "", failure("invalid_scrape_url", "Only HTTPS URLs on the standard port, without embedded credentials, can be scraped.", err)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if blockedHost(host) {
		return "", failure("url_blocked", "This host is local or private and cannot be scraped.", nil)
	}
	if ip := net.ParseIP(host); ip != nil {
		if blockedIP(ip) {
			return "", failure("url_blocked", "This host resolves to a local or private address and cannot be scraped.", nil)
		}
	} else {
		if resolver == nil {
			resolver = net.DefaultResolver
		}
		ips, err := resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return "", failure("url_resolution_failed", "The page host could not be safely verified.", err)
		}
		if len(ips) == 0 {
			return "", failure("url_resolution_failed", "The page host did not resolve to a public address.", errors.New("no DNS records"))
		}
		for _, addr := range ips {
			if blockedIP(addr.IP) {
				return "", failure("url_blocked", "This host resolves to a local or private address and cannot be scraped.", nil)
			}
		}
	}
	u.Host = formatURLHost(host, "")
	u.Fragment = ""
	return u.String(), nil
}

func blockedHost(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".home.arpa")
}

func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	ip = ip.To16()
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// CGNAT is not covered by net.IP.IsPrivate.
		if v4[0] == 100 && v4[1]&0xc0 == 64 {
			return true
		}
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() ||
		!ip.IsGlobalUnicast()
}

func normalizeScrapeAllowlistURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Port() != "" && u.Port() != "443") {
		return "", fmt.Errorf("invalid HTTPS URL")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	u.Host = formatURLHost(host, "")
	u.Fragment = ""
	return u.String(), nil
}

func formatURLHost(host, port string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return host + ":" + port
	}
	return host
}
