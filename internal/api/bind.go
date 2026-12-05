package api

import (
	"fmt"
	"net"
)

// CheckBind refuses a listen address reachable beyond the host unless
// authentication is configured or insecure is set: without auth every client
// would act as the local principal.
func CheckBind(listen string, authConfigured, insecure bool) error {
	if authConfigured || insecure {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("server.listen %q: %w", listen, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("server.listen %q is not a loopback address and authentication is not configured: pass --insecure to serve everyone as the local principal", listen)
}
