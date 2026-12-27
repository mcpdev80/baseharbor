package devgateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"golang.org/x/sync/errgroup"
)

// Reserve time in the verification sweep for other routes and retry a stalled upstream.
const gatewayBrowserProbeTimeout = 4 * time.Second
const gatewayBrowserProbeConcurrency = 4

type gatewayAuthorityTransport struct {
	http.RoundTripper
}

func (t gatewayAuthorityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusMisdirectedRequest {
		response.Body.Close()
		return nil, errors.New("HTTP 421: browser request reached the wrong upstream authority")
	}
	return response, nil
}

func VerifyHosts(ctx context.Context, target string, hosts []string) error {
	wanted := map[string]struct{}{}
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host != "" {
			wanted[host] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	current, roots, err := loadGatewayVerification(target)
	if err != nil {
		return err
	}
	seen := map[string]struct{}{}
	var selected []Route
	for _, route := range current.Routes {
		if _, ok := wanted[route.Host]; !ok {
			continue
		}
		seen[route.Host] = struct{}{}
		selected = append(selected, route)
	}
	errs := verifyGatewayRoutes(ctx, current, roots, selected)
	for host := range wanted {
		if _, ok := seen[host]; !ok {
			errs = append(errs, fmt.Errorf("%s is not registered in the development gateway", host))
		}
	}
	return errors.Join(errs...)
}

// VerifyOwnedRootURL returns the HTTPS root only when the selected owner owns
// the registered host's root route and that route answers on its recorded port.
func VerifyOwnedRootURL(ctx context.Context, target, owner, host string) (string, error) {
	current, roots, err := loadGatewayVerification(target)
	if err != nil {
		return "", err
	}
	if current.HostPort < 1 || current.HostPort > 65535 {
		return "", errors.New("development gateway has no valid recorded port")
	}
	host = strings.ToLower(strings.TrimSpace(host))
	var root Route
	for _, route := range current.Routes {
		if route.Host != host || (route.PathPrefix != "" && route.PathPrefix != "/") {
			continue
		}
		if root.Key != "" || route.Owner != owner || managementLandingPath(route) != "/" {
			return "", errors.New("development gateway root route has ambiguous or different ownership")
		}
		root = route
	}
	if root.Key == "" {
		return "", errors.New("development gateway root route is not registered")
	}
	address := current.BindAddress
	if address == "" {
		address = "127.0.0.1"
	}
	if err := verifyRouteBound(ctx, roots, root, current.HostPort, address); err != nil {
		return "", err
	}
	return canonicalURL(root.Host, current.HostPort) + "/", nil
}

func loadGatewayVerification(target string) (state, *x509.CertPool, error) {
	files, err := FilesFor(target)
	if err != nil {
		return state{}, nil, err
	}
	current, err := loadState(files.State)
	if err != nil {
		return state{}, nil, err
	}
	if len(current.Routes) == 0 {
		return current, nil, nil
	}
	caPEM, err := os.ReadFile(files.CA)
	if err != nil {
		return state{}, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return state{}, nil, errors.New("development gateway CA contains no certificates")
	}
	return current, roots, nil
}

func verifyGatewayRoutes(ctx context.Context, current state, roots *x509.CertPool, selected []Route) []error {
	address := current.BindAddress
	if address == "" {
		address = "127.0.0.1"
	}
	var workers errgroup.Group
	workers.SetLimit(gatewayBrowserProbeConcurrency)
	results := make([]error, len(selected))
	for i, route := range selected {
		workers.Go(func() error {
			allowed := relatedRedirectURLs(current.Routes, route, current.HostPort)
			canonical := verifyRouteBound(ctx, roots, route, current.HostPort, address, allowed...)
			if current.IPAccessAddress != "" && route.DirectIPPort > 0 {
				canonical = errors.Join(canonical, verifyDirectIPRoute(ctx, roots, current, route))
			}
			results[i] = canonical
			return nil
		})
	}
	_ = workers.Wait()
	return results
}

func verifyDirectIPRoute(ctx context.Context, roots *x509.CertPool, current state, route Route) error {
	address := current.IPAccessAddress
	port := route.DirectIPPort
	directURL := "https://" + net.JoinHostPort(address, strconv.Itoa(port)) + managementLandingPath(route)
	allowed := make([]string, 0, len(current.Routes))
	for _, candidate := range current.Routes {
		if candidate.Owner == route.Owner && candidate.DirectIPPort > 0 {
			allowed = append(allowed, "https://"+net.JoinHostPort(address, strconv.Itoa(candidate.DirectIPPort)))
		}
	}
	dialer := &net.Dialer{}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: address},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, destination)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: gatewayAuthorityTransport{transport}, Timeout: gatewayBrowserProbeTimeout}
	if err := serviceaccess.VerifyBrowserRouteWithAllowedAuthorities(ctx, client, directURL, allowed...); err != nil {
		return routeVerificationFailure("management UI IP "+route.ManagementKey, err)
	}
	return nil
}

func relatedRedirectURLs(routes []Route, route Route, hostPort int) []string {
	if !strings.HasSuffix(route.Key, "/admin") && !strings.HasSuffix(route.Key, "/identity-admin") {
		return nil
	}
	for _, candidate := range routes {
		if candidate.Owner != route.Owner {
			continue
		}
		if strings.HasSuffix(candidate.Key, "/login") || strings.HasSuffix(candidate.Key, "/identity") {
			return []string{canonicalURL(candidate.Host, hostPort)}
		}
	}
	return nil
}

func verifyRoute(ctx context.Context, roots *x509.CertPool, route Route, hostPort int, allowedURLs ...string) error {
	return verifyRouteBound(ctx, roots, route, hostPort, "127.0.0.1", allowedURLs...)
}

func verifyRouteBound(ctx context.Context, roots *x509.CertPool, route Route, hostPort int, address string, allowedURLs ...string) error {
	dialer := &net.Dialer{}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
		},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(destination)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(address, port))
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: gatewayAuthorityTransport{transport}, Timeout: gatewayBrowserProbeTimeout}
	if err := serviceaccess.VerifyBrowserRouteWithAllowedAuthorities(ctx, client, canonicalURL(route.Host, hostPort)+managementLandingPath(route), allowedURLs...); err != nil {
		return routeVerificationFailure(route.Host, err)
	}
	return nil
}

func routeVerificationFailure(host string, err error) error {
	if err == nil {
		return nil
	}
	for _, status := range []string{"502", "503", "504"} {
		if strings.Contains(err.Error(), "browser surface final response is HTTP "+status) {
			return fmt.Errorf("%s: application upstream unavailable (HTTP %s); verify the workload listener matches exposure.http.port and the selected Target network is reachable", host, status)
		}
	}
	return fmt.Errorf("%s: %w", host, err)
}

func Verify(ctx context.Context, target string) error {
	current, roots, err := loadGatewayVerification(target)
	if err != nil {
		return err
	}

	verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	pending := append([]Route(nil), current.Routes...)
	for {
		results := verifyGatewayRoutes(verifyCtx, current, roots, pending)
		retry := pending[:0]
		for i, result := range results {
			if result != nil {
				retry = append(retry, pending[i])
			}
		}
		if len(retry) == 0 {
			return nil
		}
		pending = retry
		select {
		case <-verifyCtx.Done():
			return errors.Join(results...)
		case <-ticker.C:
		}
	}
}

func managementLandingPath(route Route) string {
	if route.LandingPath != "" {
		return route.LandingPath
	}
	return "/"
}
