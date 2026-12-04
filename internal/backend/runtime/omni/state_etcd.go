// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/cosi-project/runtime/pkg/state/impl/store"
	"github.com/cosi-project/runtime/pkg/state/impl/store/compression"
	"github.com/cosi-project/runtime/pkg/state/impl/store/encryption"
	"github.com/cosi-project/state-etcd/pkg/state/impl/etcd"
	"github.com/hashicorp/go-multierror"
	"go.etcd.io/etcd/client/pkg/v3/transport"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/pkg/v3/featuregate"
	"go.etcd.io/etcd/server/v3/embed"
	"go.etcd.io/etcd/server/v3/etcdserver/api/v3rpc"
	"go.etcd.io/etcd/server/v3/features"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/panichandler"
	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/backend/ratelimit"
	"github.com/siderolabs/omni/internal/backend/runtime/keyprovider"
	"github.com/siderolabs/omni/internal/pkg/config"
)

const (
	// compressionThresholdBytes is the minimum marshaled size of the data to be considered for compression.
	compressionThresholdBytes = 2048

	// embeddedConnBufferSize is the buffer size of the in-memory connection to the embedded etcd.
	embeddedConnBufferSize = 1024 * 1024
)

func newEtcdPersistentState(ctx context.Context, params *config.Params, observer etcd.ObserverFunc, throttler *ratelimit.Throttler, logger *zap.Logger) (state *PersistentState, err error) {
	accountID := params.Account.GetId()
	prefix := fmt.Sprintf("/omni/%s", url.PathEscape(accountID))

	var etcdState EtcdState

	etcdState, err = getEtcdState(&params.Storage.Default.Etcd, logger)
	if err != nil {
		return nil, err
	}

	defer func() {
		if err != nil {
			logger.Error("closing etcd state after the error")

			if e := etcdState.Close(); e != nil {
				logger.Error("failed to gracefully close etcd state", zap.Error(e))
			}
		}
	}()

	embedded := params.Storage.Default.Etcd.GetEmbedded()

	runElections := params.Storage.Default.Etcd.GetRunElections()
	if runElections || !embedded {
		err = etcdState.RunElections(ctx, prefix, logger)
		if err != nil {
			return nil, err
		}
	} else {
		logger.Info(
			"skipped elections",
			zap.Bool("embedded", embedded),
			zap.Bool("force_elections", runElections),
		)
	}

	var cipher *encryption.Cipher

	cipher, err = makeCipher(accountID, params.Storage.Default.Etcd, etcdState.Client(), logger, params.Storage.Vault) //nolint:contextcheck
	if err != nil {
		return nil, err
	}

	salt := sha256.Sum256([]byte(accountID))

	coreState := etcd.NewState(
		etcdState.Client(),
		encryption.NewMarshaler(
			compression.NewMarshaler(
				store.ProtobufMarshaler{},
				compression.ZStd(),
				compressionThresholdBytes,
			),
			cipher,
		),
		etcd.WithKeyPrefix(prefix),
		etcd.WithSalt(salt[:]),
		etcd.WithObserver(observer),
		etcd.WithLimiter(throttler.LimiterFunc()),
	)

	return &PersistentState{
		State:  coreState,
		Close:  etcdState.Close,
		errors: etcdState.err(),
	}, nil
}

func makeCipher(name string, etcdParams config.EtcdParams, etcdClient etcd.Client, logger *zap.Logger, vaultConfig config.Vault) (*encryption.Cipher, error) {
	publicKeys, err := loadPublicKeys(etcdParams)
	if err != nil {
		return nil, err
	}

	loader, err := NewLoader(etcdParams.GetPrivateKeySource(), logger, vaultConfig)
	if err != nil {
		return nil, err
	}

	privateKey, err := loader.PrivateKey()
	if err != nil {
		return nil, err
	}

	provider, err := keyprovider.New(etcdClient, hexHash(name), privateKey, publicKeys, logger)
	if err != nil {
		return nil, err
	}

	return encryption.NewCipher(provider), nil
}

func hexHash(name string) string {
	result := sha256.Sum256([]byte(name))

	return hex.EncodeToString(result[:])
}

func loadPublicKeys(params config.EtcdParams) ([]keyprovider.PublicKeyData, error) {
	publicKeys := make([]keyprovider.PublicKeyData, 0, len(params.PublicKeyFiles))

	for _, source := range params.PublicKeyFiles {
		fileData, err := os.ReadFile(source)
		if err != nil {
			return nil, fmt.Errorf("failed to read public key file '%s': %w", source, err)
		}

		data, err := keyprovider.MakePublicKeyData(string(fileData))
		if err != nil {
			return nil, fmt.Errorf("incorrect public key data '%s': %w", source, err)
		}

		publicKeys = append(publicKeys, data)
	}

	return publicKeys, nil
}

func getEtcdState(params *config.EtcdParams, logger *zap.Logger) (EtcdState, error) {
	logger = logger.With(logging.Component("server"))

	if params.GetEmbedded() {
		return getEmbeddedEtcdState(params, logger)
	}

	return getExternalEtcdState(params, logger)
}

// getEmbeddedEtcdState runs the embedded etcd and creates a client for it.
func getEmbeddedEtcdState(params *config.EtcdParams, logger *zap.Logger) (EtcdState, error) {
	// never enable debug logs for etcd, they are too chatty
	logger = logging.IncreaseLevel(logger, zap.InfoLevel).With(logging.Component("embedded_etcd"))

	embeddedDBPath := params.GetEmbeddedDBPath()
	logger.Info("starting embedded etcd server", zap.String("data_dir", embeddedDBPath))

	cfg := embed.NewConfig()
	cfg.Dir = embeddedDBPath
	cfg.EnableGRPCGateway = false
	cfg.LogLevel = "info"
	cfg.ZapLoggerBuilder = embed.NewZapLoggerBuilder(logger)
	cfg.AuthToken = ""
	cfg.AutoCompactionMode = "periodic"
	cfg.AutoCompactionRetention = "5h"
	cfg.UnsafeNoFsync = params.GetEmbeddedUnsafeFsync()
	cfg.WarningUnaryRequestDuration = embed.DefaultWarningUnaryRequestDuration
	cfg.ServerFeatureGate.(featuregate.MutableFeatureGate).SetFromMap(map[string]bool{ //nolint:errcheck,forcetypeassert
		string(features.CompactHashCheck):    true,
		string(features.InitialCorruptCheck): true,
	})

	// Omni connects to the embedded etcd in-memory, so no listeners are needed by default
	cfg.ListenPeerUrls = nil
	cfg.ListenClientUrls = nil

	if certFile := params.GetEmbeddedCertFile(); certFile != "" {
		caFile, err := embeddedEtcdCAFile(params)
		if err != nil {
			return nil, err
		}

		cfg.ClientTLSInfo = transport.TLSInfo{
			CertFile:       certFile,
			KeyFile:        params.GetEmbeddedKeyFile(),
			TrustedCAFile:  caFile,
			ClientCertAuth: true,
		}

		for _, endpoint := range params.Endpoints {
			clientURL, err := url.Parse(endpoint)
			if err != nil {
				return nil, fmt.Errorf("failed to parse URL: %w", err)
			}

			clientURL.Scheme = "https" // never serve plain text

			cfg.ListenClientUrls = append(cfg.ListenClientUrls, *clientURL)
		}
	}

	embeddedServer, err := embed.StartEtcd(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to start embedded etcd: %w", err)
	}

	errs := make(chan error, 1)

	panichandler.Go(func() {
		for etcdErr := range embeddedServer.Err() {
			if etcdErr != nil {
				errs <- etcdErr

				return
			}
		}
	}, logger)

	// give etcd some time to start
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()

	select {
	case <-embeddedServer.Server.ReadyNotify():
	case etcdErr := <-embeddedServer.Err():
		embeddedServer.Close()

		if etcdErr != nil {
			return nil, fmt.Errorf("etcd failed to start: %w", etcdErr)
		}

		return nil, errors.New("etcd failed to start")
	case <-time.After(15 * time.Second):
		embeddedServer.Close()

		return nil, errors.New("etcd failed to start")
	}

	// in-memory connection, not v3client: it has issues with canceled watches (see https://github.com/cosi-project/state-etcd/pull/156)
	lis := bufconn.Listen(embeddedConnBufferSize)
	grpcServer := v3rpc.Server(embeddedServer.Server, nil, nil)

	panichandler.Go(func() {
		if serveErr := grpcServer.Serve(lis); serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
			logger.Error("embedded etcd gRPC server failed", zap.Error(serveErr))
		}
	}, logger)

	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{"embedded"},
		DialTimeout: 5 * time.Second,
		DialOptions: []grpc.DialOption{
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(constants.GRPCMaxMessageSize)),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		},
		// never enable debug logs for etcd client, they are too chatty
		Logger: logging.IncreaseLevel(logger, zap.InfoLevel).With(logging.Component("etcd_client")),
	})
	if err != nil {
		grpcServer.Stop()
		embeddedServer.Close()

		return nil, err
	}

	return &embeddedEtcd{
		client:         cli,
		elections:      map[string]*etcdElections{},
		errors:         errs,
		embeddedServer: embeddedServer,
		grpcServer:     grpcServer,
	}, nil
}

// embeddedEtcdCAFile returns the CA file to verify the client certificates with.
//
// Without a CA file, the certificate is its own CA, so it must not be a chain: every certificate in it would be trusted.
func embeddedEtcdCAFile(params *config.EtcdParams) (string, error) {
	if caFile := params.GetEmbeddedCaFile(); caFile != "" {
		return caFile, nil
	}

	certFile := params.GetEmbeddedCertFile()

	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return "", fmt.Errorf("failed to read the embedded etcd certificate: %w", err)
	}

	var count int

	for block, rest := pem.Decode(certPEM); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			count++
		}
	}

	if count != 1 {
		return "", fmt.Errorf("the embedded etcd certificate file must contain a single certificate when no CA file is set, found %d", count)
	}

	return certFile, nil
}

// getExternalEtcdState creates a client for the external etcd.
func getExternalEtcdState(params *config.EtcdParams, logger *zap.Logger) (EtcdState, error) {
	if len(params.Endpoints) == 0 {
		return nil, errors.New("no etcd endpoints provided")
	}

	certFile := params.GetCertFile()
	keyFile := params.GetKeyFile()
	caFile := params.GetCaFile()
	logger.Info(
		"starting etcd client",
		zap.Strings("endpoints", params.Endpoints),
		zap.String("cert_path", certFile),
		zap.String("key_path", keyFile),
		zap.String("ca_path", caFile),
	)

	tlsInfo := transport.TLSInfo{
		CertFile:      certFile,
		KeyFile:       keyFile,
		TrustedCAFile: caFile,
	}

	tlsConfig, err := tlsInfo.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("error building etcd client TLS config: %w", err)
	}

	cli, err := clientv3.New(clientv3.Config{
		Endpoints:            params.Endpoints,
		DialKeepAliveTime:    params.GetDialKeepAliveTime(),
		DialKeepAliveTimeout: params.GetDialKeepAliveTimeout(),
		DialTimeout:          5 * time.Second,
		DialOptions: []grpc.DialOption{
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(constants.GRPCMaxMessageSize)),
		},
		TLS: tlsConfig,
		// never enable debug logs for etcd client, they are too chatty
		Logger: logging.IncreaseLevel(logger, zap.InfoLevel).With(logging.Component("etcd_client")),
	})
	if err != nil {
		return nil, err
	}

	return &externalEtcd{
		elections: map[string]*etcdElections{},
		client:    cli,
	}, nil
}

// EtcdState starts etcd backed COSI state.
type EtcdState interface {
	Client() *clientv3.Client
	Close() error
	RunElections(context.Context, string, *zap.Logger) error
	StopElections(string) error

	err() <-chan error
}

type etcdState struct {
	client      *clientv3.Client
	elections   map[string]*etcdElections
	errors      chan error
	electionsMu sync.Mutex
}

// RunElections allows using global concurrency locks in Omni.
func (e *etcdState) RunElections(ctx context.Context, prefix string, logger *zap.Logger) error {
	elections := newEtcdElections(logger)

	e.electionsMu.Lock()
	e.elections[prefix] = elections
	e.electionsMu.Unlock()

	return elections.run(ctx, e.client, prefix, e.errors)
}

// StopElections unlocks the used prefix.
func (e *etcdState) StopElections(prefix string) error {
	e.electionsMu.Lock()
	defer e.electionsMu.Unlock()

	ee, ok := e.elections[prefix]
	if !ok {
		return nil
	}

	if err := ee.stop(); err != nil {
		return err
	}

	delete(e.elections, prefix)

	return nil
}

func (e *etcdState) stopAllElections() error {
	e.electionsMu.Lock()
	defer e.electionsMu.Unlock()

	for _, ee := range e.elections {
		if err := ee.stop(); err != nil {
			return err
		}
	}

	return nil
}

func (e *etcdState) err() <-chan error {
	return e.errors
}

type embeddedEtcd struct {
	embeddedServer *embed.Etcd
	grpcServer     *grpc.Server
	etcdState
}

func (e *embeddedEtcd) Client() *clientv3.Client {
	return e.client
}

func (e *embeddedEtcd) Close() error {
	var errs error

	if err := e.stopAllElections(); err != nil && !errors.Is(err, context.Canceled) {
		errs = multierror.Append(errs, err)
	}

	if err := e.client.Close(); err != nil && !errors.Is(err, context.Canceled) {
		errs = multierror.Append(errs, err)
	}

	e.grpcServer.Stop()
	e.embeddedServer.Close()

	select {
	case <-e.embeddedServer.Server.StopNotify():
	case <-time.After(15 * time.Second):
		errs = multierror.Append(errs, errors.New("timeout stopping etcd server"))
	}

	return errs
}

type externalEtcd struct {
	etcdState
}

func (e *externalEtcd) Client() *clientv3.Client {
	return e.client
}

func (e *externalEtcd) Close() error {
	if err := e.stopAllElections(); err != nil {
		return err
	}

	return e.client.Close()
}
