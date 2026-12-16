package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
)

func ValidateHost(host string) error {
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if !IsPublicIP(ip) {
			return fmt.Errorf("host resolves to a non-public IP address")
		}
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("resolve host: %w", err)
	}
	if len(ips) == 0 {
		return errors.New("host has no IP addresses")
	}
	for _, ip := range ips {
		if !IsPublicIP(ip) {
			return errors.New("host resolves to a non-public IP address")
		}
	}
	return nil
}

func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		for _, block := range []string{
			"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
			"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
			"192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15",
			"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		} {
			_, subnet, _ := net.ParseCIDR(block)
			if subnet.Contains(ipv4) {
				return false
			}
		}
		return true
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	return true
}

func Control(_ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("parse resolved address: %w", err)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !IsPublicIP(ip) {
		return errors.New("connection blocked: destination is not a public IP address")
	}
	return nil
}

func DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Control: Control}
	return dialer.DialContext(ctx, network, address)
}
