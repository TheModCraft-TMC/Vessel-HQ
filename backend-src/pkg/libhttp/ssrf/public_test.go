package ssrf

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/stretchr/testify/require"
)

func TestIsPublicAddr(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"8.8.8.8", "1.1.1.1", "2001:4860:4860::8888", "168.63.129.17", "2001:30::1"} {
		require.True(t, IsPublicAddr(netip.MustParseAddr(value)), value)
	}

	for _, value := range []string{
		"127.0.0.1", "127.8.9.10", "::1", // loopback
		"10.1.2.3", "172.16.0.1", "192.168.1.1", "fd00:ec2::254", // private, incl. AWS IPv6 metadata
		"169.254.169.254", "fe80::1", // link-local, incl. cloud metadata
		"100.100.100.200", // shared address space (Alibaba metadata)
		"0.0.0.0", "::", "224.0.0.1", "255.255.255.255",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", // IPv4-mapped
		"64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", // NAT64 / 6to4 wrapping 169.254.169.254
		"198.18.0.1", "240.0.0.1",
		"::7f00:1", "::a9fe:a9fe", // IPv4-compatible loopback / metadata
		"::ffff:0:7f00:1", // IPv4-translated
		"192.88.99.1", "168.63.129.16",
		"2001:2::1", "2001:10::1", "2001:20::1", "3fff::1",
		"2001:4860:4860::8888%eth0", // zoned
	} {
		require.False(t, IsPublicAddr(netip.MustParseAddr(value)), value)
	}
}

// The public-only transport refuses non-public addresses when the allowlist is
// unconfigured, off, in audit mode, or enforcing a list that allows everything.
func TestPublicTransportRefusesNonPublicDestinationsInEveryMode(t *testing.T) {
	received := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received++ }))
	defer server.Close()

	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)
	port := parsed.Port()

	previous := globalDialer.Load()
	defer globalDialer.Store(previous)

	for _, service := range []*staticService{nil, newStaticService(portainer.SSRFModeOff, nil), newStaticService(portainer.SSRFModeAudit, nil), newStaticService(portainer.SSRFModeEnforce, []string{"0.0.0.0/0", "::/0", "localhost"})} {
		if service == nil {
			globalDialer.Store(nil)
		} else {
			require.NoError(t, Configure(service))
		}

		client := &http.Client{Transport: NewPublicTransport()}
		for _, target := range []string{server.URL, "http://localhost:" + port, "http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/", "http://[::1]/"} {
			response, err := client.Get(target)
			if response != nil {
				_ = response.Body.Close()
			}
			require.ErrorIs(t, err, ErrDestinationRefused, target)
		}
	}

	require.Zero(t, received)
}

func TestNotAllowedErrorIsTyped(t *testing.T) {
	t.Parallel()

	d := &safeDialer{service: newStaticService(portainer.SSRFModeEnforce, []string{"8.8.8.8"})}
	err := d.checkHost(t.Context(), "10.0.0.1")
	require.ErrorIs(t, err, ErrNotAllowed)
	require.Equal(t, "ssrf: destination 10.0.0.1 is not in the allowlist", err.Error())
	require.NotErrorIs(t, ErrDestinationRefused, ErrNotAllowed)
}
