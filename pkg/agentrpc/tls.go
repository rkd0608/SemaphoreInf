// Package agentrpc implements the generated, authenticated lifecycle-only CP/agent wall.
package agentrpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/url"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

// LoadTLS requires certificates signed by the configured CA on both sides. Certificates
// require DNS/IP SANs for endpoints plus the exact role URI configured on the peer.
func LoadTLS(certFile, keyFile, caFile string) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, errors.New("agentrpc: invalid local identity")
	}
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, errors.New("agentrpc: CA unavailable")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, errors.New("agentrpc: invalid CA")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certificate}, RootCAs: roots, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

func validURI(identity string) bool {
	u, err := url.Parse(identity)
	return err == nil && u.Scheme == "spiffe" && u.Host != "" && u.Path != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func hasIdentity(state tls.ConnectionState, identity string) bool {
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return false
	}
	for _, u := range state.PeerCertificates[0].URIs {
		if u.String() == identity {
			return true
		}
	}
	return false
}

func Client(address string, config *tls.Config, serverURI string) (*grpc.ClientConn, error) {
	if config == nil || config.InsecureSkipVerify || config.RootCAs == nil || len(config.Certificates) == 0 || !validURI(serverURI) {
		return nil, errors.New("agentrpc: authenticated client configuration required")
	}
	secure := config.Clone()
	secure.MinVersion = tls.VersionTLS13
	prior := secure.VerifyConnection
	secure.VerifyConnection = func(state tls.ConnectionState) error {
		if prior != nil {
			if err := prior(state); err != nil {
				return err
			}
		}
		if !hasIdentity(state, serverURI) {
			return errors.New("agentrpc: unexpected server identity")
		}
		return nil
	}
	return grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(secure)), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(2<<20), grpc.MaxCallSendMsgSize(2<<20)), grpc.WithDisableRetry())
}

func Server(config *tls.Config, clientURI string) (*grpc.Server, error) {
	if config == nil || config.InsecureSkipVerify || config.ClientCAs == nil || len(config.Certificates) == 0 || !validURI(clientURI) {
		return nil, errors.New("agentrpc: authenticated server configuration required")
	}
	secure := config.Clone()
	secure.MinVersion = tls.VersionTLS13
	secure.ClientAuth = tls.RequireAndVerifyClientCert
	checkPeer := func(ctx context.Context) error {
		p, ok := peer.FromContext(ctx)
		if !ok {
			return status.Error(codes.Unauthenticated, "peer identity required")
		}
		info, ok := p.AuthInfo.(credentials.TLSInfo)
		if !ok || !hasIdentity(info.State, clientURI) {
			return status.Error(codes.PermissionDenied, "peer identity rejected")
		}
		return nil
	}
	interceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if err := checkPeer(ctx); err != nil {
			return nil, err
		}
		limit := 64 << 10
		if info.FullMethod == agentpb.AgentMediaService_Relay_FullMethodName || info.FullMethod == agentpb.AgentMediaService_ConfirmEmission_FullMethodName {
			limit = 2 << 20
		}
		message, ok := req.(proto.Message)
		if !ok || proto.Size(message) > limit {
			return nil, status.Error(codes.ResourceExhausted, "RPC message bound exceeded")
		}
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return next(bounded, req)
	}
	streamInterceptor := func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
		if err := checkPeer(stream.Context()); err != nil {
			return err
		}
		return next(srv, stream)
	}

	return grpc.NewServer(grpc.Creds(credentials.NewTLS(secure)), grpc.UnaryInterceptor(interceptor), grpc.StreamInterceptor(streamInterceptor), grpc.MaxRecvMsgSize(2<<20), grpc.MaxSendMsgSize(2<<20), grpc.MaxConcurrentStreams(64), grpc.ConnectionTimeout(5*time.Second)), nil
}
