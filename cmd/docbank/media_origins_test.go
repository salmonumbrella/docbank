package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/config"
)

func TestConfigureMediaOriginsBuildsCapPolicy(t *testing.T) {
	base := mediaOriginTestConfig()
	policies, probes, err := configureMediaOrigins(base)
	require.NoError(t, err)
	policy := policies["team-cap"]
	require.Equal(t, "https://cap.example.test", policy.ExactOrigin)
	require.NotNil(t, policy.RecognizePath)
	require.False(t, policy.AcquisitionAvailable)
	require.Contains(t, probes, "team-cap")

	mutations := []struct {
		name string
		edit func(*config.Config)
	}{
		{name: "deployment revision", edit: func(cfg *config.Config) {
			origin := cfg.MediaOrigins["team-cap"]
			origin.DeploymentRevision = "v-next"
			cfg.MediaOrigins["team-cap"] = origin
		}},
		{name: "allowed CIDRs", edit: func(cfg *config.Config) {
			origin := cfg.MediaOrigins["team-cap"]
			origin.AllowedCIDRs = []string{"127.0.0.1/32"}
			cfg.MediaOrigins["team-cap"] = origin
		}},
		{name: "SPKI pin", edit: func(cfg *config.Config) {
			origin := cfg.MediaOrigins["team-cap"]
			origin.SPKISHA256 = []string{strings.Repeat("b", 64)}
			cfg.MediaOrigins["team-cap"] = origin
		}},
		{name: "credential binding", edit: func(cfg *config.Config) {
			cfg.CredentialBindings["cap-b"] = config.CredentialBindingConfig{EnvironmentVariable: "CAP_API_KEY_B"}
			origin := cfg.MediaOrigins["team-cap"]
			origin.CredentialBinding = "credential:cap-b"
			cfg.MediaOrigins["team-cap"] = origin
		}},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			cfg := mediaOriginTestConfig()
			mutation.edit(&cfg)
			changed, _, err := configureMediaOrigins(cfg)
			require.NoError(t, err)
			require.NotEqual(t, policy.ResolverFingerprint, changed["team-cap"].ResolverFingerprint)
		})
	}

	for _, endpoint := range []string{"https://cap.example.test.:443", "https://bücher.example:443"} {
		cfg := mediaOriginTestConfig()
		origin := cfg.MediaOrigins["team-cap"]
		origin.Endpoint = endpoint
		cfg.MediaOrigins["team-cap"] = origin
		require.Error(t, cfg.Validate(), endpoint)
	}
}

func mediaOriginTestConfig() config.Config {
	cfg := config.Default()
	cfg.CredentialBindings["cap-a"] = config.CredentialBindingConfig{EnvironmentVariable: "CAP_API_KEY"}
	cfg.MediaOrigins["team-cap"] = config.MediaOriginConfig{
		Endpoint: "HTTPS://Cap.Example.Test:443", AllowedCIDRs: []string{"127.0.0.0/8"},
		SPKISHA256: []string{strings.Repeat("a", 64)}, ProxyMode: "disabled",
		ConnectTimeout: config.Duration(time.Second), KeepAlive: config.Duration(time.Second),
		TLSHandshakeTimeout: config.Duration(time.Second),
		Provider:            "cap.self-hosted", CredentialBinding: "credential:cap-a",
		DeploymentRevision: "v-synthetic", ProbeTimeout: config.Duration(time.Second),
	}
	return cfg
}

func TestMediaOriginFileBindingAuthenticates(t *testing.T) {
	var requests atomic.Int32
	authorization := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		authorization <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(server.Close)
	cert := server.Certificate()
	certPath := filepath.Join(t.TempDir(), "server.pem")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600))
	t.Setenv("SSL_CERT_FILE", certPath)
	cfg := mediaOriginTestConfig()
	cfg.CredentialBindings["cap-a"] = config.CredentialBindingConfig{File: bindingTestFile(t, "synthetic-cap-key")}
	origin := cfg.MediaOrigins["team-cap"]
	origin.Endpoint = server.URL
	pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	origin.SPKISHA256 = []string{hex.EncodeToString(pin[:])}
	cfg.MediaOrigins["team-cap"] = origin
	_, probes, err := configureMediaOrigins(cfg)
	require.NoError(t, err)
	evidence, err := probes["team-cap"](t.Context())
	require.NoError(t, err)
	require.Equal(t, int32(1), requests.Load())
	require.Equal(t, "Bearer synthetic-cap-key", <-authorization)
	require.Equal(t, "verified", evidence.ProbeState)
}
