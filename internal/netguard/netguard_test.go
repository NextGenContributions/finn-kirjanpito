package netguard

import (
	"net"
	"testing"
)

func TestControlRejectsNonPublicResolvedIPs(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1:443", "10.0.0.1:443", "169.254.169.254:80",
		"192.168.1.1:443", "[::1]:443", "[fe80::1]:443",
	} {
		if err := Control("tcp", address, nil); err == nil {
			t.Errorf("Control accepted %s", address)
		}
	}
	if err := Control("tcp", "8.8.8.8:443", nil); err != nil {
		t.Fatalf("Control rejected public IP: %v", err)
	}
}

func TestValidateHostRejectsPrivateIPLiteral(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "::1"} {
		if err := ValidateHost(host); err == nil {
			t.Errorf("ValidateHost accepted %s", host)
		}
	}
	if !IsPublicIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public IPv4 rejected")
	}
}
