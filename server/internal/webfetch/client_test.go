package webfetch

import (
	"testing"

	"code.dny.dev/ssrf"
	"github.com/stretchr/testify/require"
)

// The guard runs before connecting, so none of these tests touch the network.

func TestClientRefusesLoopback(t *testing.T) {
	_, err := Get("http://127.0.0.1/")
	require.ErrorIs(t, err, ssrf.ErrProhibitedIP)
}

func TestClientRefusesCloudMetadataEndpoint(t *testing.T) {
	_, err := Get("http://169.254.169.254/latest/meta-data/")
	require.ErrorIs(t, err, ssrf.ErrProhibitedIP)
}

func TestClientRefusesPrivateAddressMappedIntoIPv6(t *testing.T) {
	_, err := Get("http://[::ffff:10.0.0.1]/")
	require.ErrorIs(t, err, ssrf.ErrProhibitedIP)
}

func TestClientRefusesPrivateAddressBehindNAT64(t *testing.T) {
	_, err := Get("http://[64:ff9b::a00:1]/")
	require.ErrorIs(t, err, ssrf.ErrProhibitedIP)
}

func TestClientRefusesPortsOtherThanHTTPAndHTTPS(t *testing.T) {
	_, err := Get("http://8.8.8.8:6379/")
	require.ErrorIs(t, err, ssrf.ErrProhibitedPort)
}
