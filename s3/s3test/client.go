package s3test

import (
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/s3"
)

// Config returns a client configuration for bucket on s, in the given
// addressing style, signed with the server's access key and [SecretKey].
//
// Path style uses [Server.URL], [Server.CAPEM] and a policy that allows
// private addresses: the production dial path and policy checks run against
// the fake. Virtual-hosted style uses [Server.VirtualURL], which needs the
// client from [Server.HTTPClient] (pass it with [s3.WithHTTPClient]); [Client]
// does that for you.
func (s *Server) Config(bucket string, pathStyle bool) s3.Config {
	cfg := s3.Config{
		Endpoint:  s.URL(),
		Region:    "test-region",
		Bucket:    bucket,
		AccessKey: s.accessKey,
		SecretKey: redact.NewSecret(SecretKey),
		PathStyle: pathStyle,
	}
	if pathStyle {
		cfg.CABundlePEM = s.CAPEM()
		cfg.Policy = &netpolicy.Policy{AllowPrivate: true}
	} else {
		cfg.Endpoint = s.VirtualURL()
	}
	return cfg
}

// Client returns a client for bucket on s in the given addressing style,
// built with [Server.Config]; extra options are applied last. It fails tb
// if the client cannot be built.
func (s *Server) Client(tb testing.TB, bucket string, pathStyle bool, opts ...s3.ClientOption) *s3.Client {
	tb.Helper()
	if !pathStyle {
		opts = append([]s3.ClientOption{s3.WithHTTPClient(s.HTTPClient())}, opts...)
	}
	c, err := s3.New(s.Config(bucket, pathStyle), opts...)
	if err != nil {
		tb.Fatalf("s3test: new client: %v", err)
	}
	return c
}
