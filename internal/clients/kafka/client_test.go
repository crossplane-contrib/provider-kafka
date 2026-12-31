package kafka

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var credentials struct {
	Brokers []string `json:"brokers"`
	SASL    struct {
		Mechanism string `json:"mechanism"`
		Username  string `json:"username"`
		Password  string `json:"password"`
	} `json:"sasl"`
}

var dataTesting = []byte(os.Getenv("KAFKA_CONFIG"))

func TestNewAdminClient_ValidCredentials(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, err := NewAdminClient(ctx, dataTesting, nil)
	require.NoError(t, err, "expected no error getting the client, got: %v", err)
	assert.NotNil(t, client, "expected client to be non-nil")

	brokers, err := client.ListBrokers(ctx)
	require.NoError(t, err, "expected no error listing brokers, got: %v", err)
	assert.NotEmpty(t, brokers, "expected non-empty list of brokers")
}

func TestNewAdminClient_WrongCredentials(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	err := json.Unmarshal(dataTesting, &credentials)
	if err != nil {
		t.Fatalf("failed to unmarshal dataTesting: %v", err)
	}
	brokersFromDataTesting, err := json.Marshal(credentials.Brokers)
	if err != nil {
		t.Fatalf("failed to marshal brokers: %v", err)
	}

	badCredentials := []byte(`{
		"brokers": ` + string(brokersFromDataTesting) + `,
		"sasl": {
			"mechanism": "` + credentials.SASL.Mechanism + `",
			"username": "wrong-user",
			"password": "wrong-pass"
		}
	}`)
	client, err := NewAdminClient(ctx, badCredentials, nil)
	require.NoError(t, err, "expected no error getting the client with wrong credentials, got: %v", err)
	assert.NotNil(t, client, "expected client to be non-nil even with wrong credentials")

	brokers, err := client.ListBrokers(ctx)
	assert.Nil(t, brokers, "expected brokers to be nil on error")
	require.Error(t, err, "expected error when using a client with wrong credentials, got: %v", err)
}

func TestNewAdminClient_EmptyPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	brokersFromDataTesting, err := json.Marshal(credentials.Brokers)
	if err != nil {
		t.Fatalf("failed to marshal brokers: %v", err)
	}
	data := []byte(`{
		"brokers": ` + string(brokersFromDataTesting) + `,
		"sasl": {
			"mechanism": "` + credentials.SASL.Mechanism + `",
			"username": "` + credentials.SASL.Username + `",
			"password": ""
		}
	}`)
	client, err := NewAdminClient(ctx, data, nil)
	assert.Nil(t, client, "expected client to be nil on SASL and empty password")
	require.Error(t, err, "expected error with empty password, got nil")
}

func TestNewAdminClient_MissingSASLConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	brokersFromDataTesting, err := json.Marshal(credentials.Brokers)
	if err != nil {
		t.Fatalf("failed to marshal brokers: %v", err)
	}
	data := []byte(`{ "brokers": ` + string(brokersFromDataTesting) + ` }`)
	client, err := NewAdminClient(ctx, data, nil)
	assert.Nil(t, client, "expected client to be nil on error")
	require.Error(t, err, "expected error with missing SASL config, got nil")
}

// TestNewAdminClient_NegativeDialTimeout tests that negative DialTimeoutSeconds is rejected
func TestNewAdminClient_NegativeDialTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	data := []byte(`{
		"brokers": ["localhost:9092"],
		"tls": {
			"dialTimeoutSeconds": -5
		}
	}`)
	client, err := NewAdminClient(ctx, data, nil)
	assert.Nil(t, client, "expected client to be nil for negative timeout")
	require.Error(t, err, "expected error for negative DialTimeoutSeconds")
	require.ErrorContains(t, err, "invalid dial timeout")
	require.ErrorContains(t, err, "-5")
}

// TestNewAdminClient_ZeroDialTimeout tests that zero DialTimeoutSeconds uses default
func TestNewAdminClient_ZeroDialTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Use a valid broker address (tests that timeout=0 passes validation, doesn't test connectivity)
	data := []byte(`{
		"brokers": ["localhost:9092"],
		"tls": {
			"dialTimeoutSeconds": 0
		}
	}`)
	// Should not error on validation; zero should be treated as "use default"
	_, err := NewAdminClient(ctx, data, nil)
	require.NoError(t, err, "expected no error for zero DialTimeoutSeconds (should use default)")
}

// TestNewAdminClient_ConnectionTimeout checks which timeout applies to the connection.
// Nothing listens on the port, so the dial is refused unless the 1ns default stops it first.
// franz-go returns a refused dial, but retries one that timed out until the context ends.
func TestNewAdminClient_ConnectionTimeout(t *testing.T) {
	previous := BrokerConnectionTimeout
	BrokerConnectionTimeout = time.Nanosecond
	t.Cleanup(func() { BrokerConnectionTimeout = previous })

	for name, tc := range map[string]struct {
		creds       string
		wantTimeout bool
	}{
		"Plaintext":          {`{"brokers":["127.0.0.1:1"]}`, true},
		"TLS":                {`{"brokers":["127.0.0.1:1"],"tls":{}}`, true},
		"DialTimeoutSeconds": {`{"brokers":["127.0.0.1:1"],"tls":{"dialTimeoutSeconds":5}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := NewAdminClient(context.Background(), []byte(tc.creds), nil)
			require.NoError(t, err)
			defer client.Close()

			err = listTopics(client)
			if tc.wantTimeout {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				return
			}
			require.ErrorIs(t, err, syscall.ECONNREFUSED)
		})
	}
}

// generateTestCertificate generates a self-signed certificate and key pair for testing
func generateTestCertificate(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()

	// Generate RSA private key
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err, "failed to generate RSA key")

	// Create certificate template
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: "test.example.com",
		},
		NotBefore: time.Now(),
		NotAfter:  time.Now().Add(24 * time.Hour),
		KeyUsage:  x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
	}

	// Create self-signed certificate
	certBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	require.NoError(t, err, "failed to create certificate")

	// Encode certificate to PEM
	certPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certBytes,
	})

	// Encode private key to PEM
	keyBytes, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err, "failed to marshal private key")

	keyPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: keyBytes,
	})

	return certPEM, keyPEM
}

// TestConfigureFilePathCertificate_MissingKeyFile tests error when KeyFile is empty
func TestConfigureFilePathCertificate_MissingKeyFile(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	cp := &ClientCertificatePath{
		KeyFile:  "",
		CertFile: "/tmp/cert.crt",
	}

	err := configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for missing keyFile")
	require.ErrorContains(t, err, errMissingClientCertFileKeys)
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_MissingCertFile tests error when CertFile is empty
func TestConfigureFilePathCertificate_MissingCertFile(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	cp := &ClientCertificatePath{
		KeyFile:  "/tmp/key.key",
		CertFile: "",
	}

	err := configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for missing certFile")
	require.ErrorContains(t, err, errMissingClientCertFileKeys)
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_NilReference tests nil reference is handled gracefully
func TestConfigureFilePathCertificate_NilReference(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	err := configureFilePathCertificate(nil, tc)
	require.NoError(t, err, "expected no error for nil reference")
	assert.Empty(t, tc.Certificates, "expected no certificates to be added")
}

// TestConfigureFilePathCertificate_UnreadableCertFile tests error when cert file cannot be read
func TestConfigureFilePathCertificate_UnreadableCertFile(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	// Create a temp key file that exists
	_, keyPEM := generateTestCertificate(t)
	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.Write(keyPEM)
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: "/nonexistent/path/cert.crt",
	}

	err = configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for unreadable cert file")
	require.ErrorContains(t, err, errCannotReadClientCertFile)
	require.ErrorContains(t, err, "/nonexistent/path/cert.crt")
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_UnreadableKeyFile tests error when key file cannot be read
func TestConfigureFilePathCertificate_UnreadableKeyFile(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	// Create a temp cert file that we can read
	certPEM, _ := generateTestCertificate(t)
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM)
	require.NoError(t, err)
	certFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  "/nonexistent/path/key.key",
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for unreadable key file")
	require.ErrorContains(t, err, errCannotReadClientCertFile)
	require.ErrorContains(t, err, "/nonexistent/path/key.key")
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_InvalidPEMCert tests error when cert file contains invalid PEM
func TestConfigureFilePathCertificate_InvalidPEMCert(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	_, keyPEM := generateTestCertificate(t)

	// Create temp files
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.WriteString("not valid PEM data")
	require.NoError(t, err)
	certFile.Close()

	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.Write(keyPEM)
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for invalid PEM certificate")
	require.ErrorContains(t, err, "invalid key pair")
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_InvalidPEMKey tests error when key file contains invalid PEM
func TestConfigureFilePathCertificate_InvalidPEMKey(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	certPEM, _ := generateTestCertificate(t)

	// Create temp files
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM)
	require.NoError(t, err)
	certFile.Close()

	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.WriteString("not valid PEM data")
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for invalid PEM key")
	require.ErrorContains(t, err, "invalid key pair")
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_MismatchedKeyPair tests error when cert and key don't match
func TestConfigureFilePathCertificate_MismatchedKeyPair(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	certPEM1, _ := generateTestCertificate(t)
	_, keyPEM2 := generateTestCertificate(t)

	// Create temp files with mismatched cert and key
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM1)
	require.NoError(t, err)
	certFile.Close()

	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.Write(keyPEM2)
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.Error(t, err, "expected error for mismatched key pair")
	require.ErrorContains(t, err, "invalid key pair")
	assert.Nil(t, tc.GetClientCertificate, "expected no callback to be set")
}

// TestConfigureFilePathCertificate_HappyPath tests successful configuration with valid cert and key
func TestConfigureFilePathCertificate_HappyPath(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	certPEM, keyPEM := generateTestCertificate(t)

	// Create temp files
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM)
	require.NoError(t, err)
	certFile.Close()

	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.Write(keyPEM)
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.NoError(t, err, "expected no error for valid cert and key pair")
	require.NotNil(t, tc.GetClientCertificate, "expected GetClientCertificate callback to be set")

	// Verify the callback works by invoking it
	cert, err := tc.GetClientCertificate(&tls.CertificateRequestInfo{})
	require.NoError(t, err, "expected no error calling GetClientCertificate")
	require.NotNil(t, cert, "expected certificate to be returned")
	assert.NotEmpty(t, cert.Certificate, "expected certificate bytes to be present")
	assert.NotNil(t, cert.PrivateKey, "expected private key to be present")
}

// TestConfigureFilePathCertificate_CallbackSupportsCertificateRotation tests that callback reloads certs from disk
func TestConfigureFilePathCertificate_CallbackSupportsCertificateRotation(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	certPEM1, keyPEM1 := generateTestCertificate(t)

	// Create temp files
	certFile, err := os.CreateTemp("", "test-cert-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM1)
	require.NoError(t, err)
	certFile.Close()

	keyFile, err := os.CreateTemp("", "test-key-*.key")
	require.NoError(t, err)
	defer os.Remove(keyFile.Name())
	_, err = keyFile.Write(keyPEM1)
	require.NoError(t, err)
	keyFile.Close()

	cp := &ClientCertificatePath{
		KeyFile:  keyFile.Name(),
		CertFile: certFile.Name(),
	}

	err = configureFilePathCertificate(cp, tc)
	require.NoError(t, err, "expected no error for valid cert and key pair")
	require.NotNil(t, tc.GetClientCertificate, "expected GetClientCertificate callback to be set")

	// Verify callback returns the initial cert
	cert1, err := tc.GetClientCertificate(&tls.CertificateRequestInfo{})
	require.NoError(t, err)
	require.NotNil(t, cert1)

	// Simulate certificate rotation: write new cert/key to files
	certPEM2, keyPEM2 := generateTestCertificate(t)
	err = os.WriteFile(certFile.Name(), certPEM2, 0o644)
	require.NoError(t, err)
	err = os.WriteFile(keyFile.Name(), keyPEM2, 0o644)
	require.NoError(t, err)

	// Verify callback returns the new cert (proves it's reloading from disk)
	cert2, err := tc.GetClientCertificate(&tls.CertificateRequestInfo{})
	require.NoError(t, err)
	require.NotNil(t, cert2)

	// Certs should be different (different generated certificates)
	assert.NotEqual(t, cert1.Certificate[0], cert2.Certificate[0], "expected certificate to change after rotation")
}

// TestConfigureSecretRefCertificate_NilReference tests nil reference is handled gracefully
func TestConfigureSecretRefCertificate_NilReference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tc := &tls.Config{}

	err := configureSecretRefCertificate(ctx, nil, nil, tc)
	require.NoError(t, err, "expected no error for nil reference")
	assert.Empty(t, tc.Certificates, "expected no certificates to be added")
}

// TestConfigureCACertificateFile_HappyPath tests successful configuration
func TestConfigureCACertificateFile_HappyPath(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	certPEM, _ := generateTestCertificate(t)

	// Create temp file
	certFile, err := os.CreateTemp("", "test-ca-*.crt")
	require.NoError(t, err)
	defer os.Remove(certFile.Name())
	_, err = certFile.Write(certPEM)
	require.NoError(t, err)
	certFile.Close()

	err = configureCACertificateFile(certFile.Name(), tc)
	require.NoError(t, err, "expected no error for valid CA file")
	assert.NotNil(t, tc.RootCAs, "expected RootCAs to be set")
}

// TestConfigureCACertificateFile_NonexistentFile tests error when file doesn't exist
func TestConfigureCACertificateFile_NonexistentFile(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	err := configureCACertificateFile("/nonexistent/path/ca.crt", tc)
	require.Error(t, err, "expected error for nonexistent file")
	require.ErrorContains(t, err, errCannotReadCACertFile)
}

// TestConfigureCACertificateFile_EmptyPath tests no-op when path is empty
func TestConfigureCACertificateFile_EmptyPath(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	err := configureCACertificateFile("", tc)
	require.NoError(t, err, "expected no error for empty path")
	assert.Nil(t, tc.RootCAs, "expected RootCAs to remain nil")
}

// TestAppendCACert_ReuseExistingPool tests that existing pool is reused
func TestAppendCACert_ReuseExistingPool(t *testing.T) {
	t.Parallel()

	certPEM1, _ := generateTestCertificate(t)
	certPEM2, _ := generateTestCertificate(t)

	tc := &tls.Config{}

	// Add first cert
	err := appendCACert(certPEM1, tc)
	require.NoError(t, err)
	firstPool := tc.RootCAs

	// Add second cert - should reuse pool
	err = appendCACert(certPEM2, tc)
	require.NoError(t, err)

	assert.Same(t, firstPool, tc.RootCAs, "expected pool to be reused (same pointer)")
}

// TestAppendCACert_SystemRootsFallback tests fallback to system roots
func TestAppendCACert_SystemRootsFallback(t *testing.T) {
	t.Parallel()

	certPEM, _ := generateTestCertificate(t)

	tc := &tls.Config{}

	err := appendCACert(certPEM, tc)
	require.NoError(t, err)

	// Pool should be set (either from system or empty)
	assert.NotNil(t, tc.RootCAs, "expected RootCAs to be set")
}

// TestConfigureClientCertificate_MutualExclusivity tests that both cert options cannot be set
func TestConfigureClientCertificate_MutualExclusivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	config := &TLS{
		ClientCertificateSecretRef: &ClientCertificateSecretRef{
			Name:      "secret",
			Namespace: "default",
		},
		ClientCertificatePath: &ClientCertificatePath{
			CertFile: "/path/to/cert",
			KeyFile:  "/path/to/key",
		},
	}

	tc := &tls.Config{}

	err := configureClientCertificate(ctx, config, nil, tc)
	require.Error(t, err, "expected error when both cert options are set")
	require.ErrorContains(t, err, "cannot specify both")
	require.ErrorContains(t, err, "clientCertificateSecretRef")
	require.ErrorContains(t, err, "clientCertificatePath")
}

// TestConfigureTLSAdvanced_NilReference tests nil reference is handled gracefully
func TestConfigureTLSAdvanced_NilReference(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}

	err := configureTLSAdvanced(nil, tc)
	require.NoError(t, err, "expected no error for nil reference")
	assert.Equal(t, uint16(0), tc.MinVersion, "expected MinVersion to remain unset")
	assert.Equal(t, uint16(0), tc.MaxVersion, "expected MaxVersion to remain unset")
	assert.Nil(t, tc.CipherSuites, "expected CipherSuites to remain unset")
	assert.Nil(t, tc.CurvePreferences, "expected CurvePreferences to remain unset")
}

// TestConfigureTLSAdvanced_MinVersion_Valid tests valid TLS version configuration
func TestConfigureTLSAdvanced_MinVersion_Valid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{MinVersion: tlsVersion13}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for valid TLS version")
	assert.EqualValues(t, tls.VersionTLS13, tc.MinVersion, "expected MinVersion to be set to TLS13")
}

// TestConfigureTLSAdvanced_MinVersion_Invalid tests invalid TLS version
func TestConfigureTLSAdvanced_MinVersion_Invalid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{MinVersion: "TLS10"}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for invalid TLS version")
	require.ErrorContains(t, err, errInvalidTLSVersion)
	require.ErrorContains(t, err, "TLS10")
}

// TestConfigureTLSAdvanced_MaxVersion_Valid tests valid max TLS version
func TestConfigureTLSAdvanced_MaxVersion_Valid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{MaxVersion: tlsVersion12}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for valid TLS version")
	assert.EqualValues(t, tls.VersionTLS12, tc.MaxVersion, "expected MaxVersion to be set to TLS12")
}

// TestConfigureTLSAdvanced_MaxVersion_Invalid tests invalid max TLS version
func TestConfigureTLSAdvanced_MaxVersion_Invalid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{MaxVersion: "TLS11"}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for invalid TLS version")
	require.ErrorContains(t, err, errInvalidTLSVersion)
	require.ErrorContains(t, err, "TLS11")
}

// TestConfigureTLSAdvanced_MinVersionGreaterThanMaxVersion tests error when MinVersion > MaxVersion
func TestConfigureTLSAdvanced_MinVersionGreaterThanMaxVersion(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{MinVersion: "TLS13", MaxVersion: "TLS12"}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error when MinVersion > MaxVersion")
	require.ErrorContains(t, err, "MinVersion")
	require.ErrorContains(t, err, "MaxVersion")
	require.ErrorContains(t, err, "cannot be greater")
}

// TestConfigureTLSAdvanced_CipherSuites_Valid tests valid cipher suite configuration
func TestConfigureTLSAdvanced_CipherSuites_Valid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		CipherSuites: []string{
			"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
			"TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
		},
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for valid cipher suites")
	require.Len(t, tc.CipherSuites, 2, "expected 2 cipher suites to be configured")
}

// TestConfigureTLSAdvanced_CipherSuites_TLS13_Rejected tests that TLS 1.3 cipher suites are explicitly rejected
func TestConfigureTLSAdvanced_CipherSuites_TLS13_Rejected(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{CipherSuites: []string{"TLS_AES_128_GCM_SHA256"}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for TLS 1.3 cipher suite")
	require.ErrorContains(t, err, errInvalidCipherSuite)
	require.ErrorContains(t, err, "TLS_AES_128_GCM_SHA256")
	require.ErrorContains(t, err, "TLS 1.3")
	require.ErrorContains(t, err, "not configurable")
}

// TestConfigureTLSAdvanced_CipherSuites_MinVersionTLS13_Rejected tests that CipherSuites are rejected when MinVersion forces TLS 1.3
func TestConfigureTLSAdvanced_CipherSuites_MinVersionTLS13_Rejected(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		MinVersion: "TLS13",
		CipherSuites: []string{
			"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
		},
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error when CipherSuites are set with MinVersion=TLS13")
	require.ErrorContains(t, err, "cannot be configured in TLS13")
}

// TestConfigureTLSAdvanced_CipherSuites_MinVersionTLS12_MaxVersionTLS13_Allowed tests that CipherSuites are allowed with mixed TLS versions
func TestConfigureTLSAdvanced_CipherSuites_MinVersionTLS12_MaxVersionTLS13_Allowed(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		MinVersion: "TLS12",
		MaxVersion: "TLS13",
		CipherSuites: []string{
			"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
		},
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for CipherSuites with MinVersion=TLS12 and MaxVersion=TLS13")
	require.Len(t, tc.CipherSuites, 1, "expected 1 cipher suite to be configured")
}

// TestConfigureTLSAdvanced_CipherSuites_Invalid tests invalid cipher suite
func TestConfigureTLSAdvanced_CipherSuites_Invalid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{CipherSuites: []string{"INVALID_CIPHER_SUITE"}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for invalid cipher suite")
	require.ErrorContains(t, err, errInvalidCipherSuite)
	require.ErrorContains(t, err, "INVALID_CIPHER_SUITE")
}

// TestConfigureTLSAdvanced_CipherSuites_InsecureRejected tests that insecure cipher suites are rejected
func TestConfigureTLSAdvanced_CipherSuites_InsecureRejected(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	// TLS_RSA_WITH_AES_128_CBC_SHA is an insecure cipher suite from tls.InsecureCipherSuites()
	tlsConfig := &TLS{CipherSuites: []string{"TLS_RSA_WITH_AES_128_CBC_SHA"}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for insecure cipher suite")
	require.ErrorContains(t, err, errInvalidCipherSuite)
	// Insecure suites are no longer allowed, only those from tls.CipherSuites()
}

// TestConfigureTLSAdvanced_CipherSuites_EmptyList tests empty cipher suite list is no-op
func TestConfigureTLSAdvanced_CipherSuites_EmptyList(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{CipherSuites: []string{}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for empty cipher suites")
	assert.Nil(t, tc.CipherSuites, "expected CipherSuites to remain nil")
}

// TestConfigureTLSAdvanced_CurvePreferences_Valid tests valid curve configuration
func TestConfigureTLSAdvanced_CurvePreferences_Valid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		CurvePreferences: []string{"X25519", "P256"},
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for valid curves")
	require.Len(t, tc.CurvePreferences, 2, "expected 2 curves to be configured")
	assert.Equal(t, tls.X25519, tc.CurvePreferences[0], "expected first curve to be X25519")
	assert.Equal(t, tls.CurveP256, tc.CurvePreferences[1], "expected second curve to be P256")
}

// TestConfigureTLSAdvanced_CurvePreferences_AllValid tests all valid curves
func TestConfigureTLSAdvanced_CurvePreferences_AllValid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		CurvePreferences: []string{
			"P256", "P384", "P521", "X25519",
			"X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024",
		},
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for all valid curves")
	assert.Equal(t, []tls.CurveID{
		tls.CurveP256, tls.CurveP384, tls.CurveP521, tls.X25519,
		tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024,
	}, tc.CurvePreferences)
}

// TestConfigureTLSAdvanced_CurvePreferences_Invalid tests invalid curve
func TestConfigureTLSAdvanced_CurvePreferences_Invalid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{CurvePreferences: []string{"InvalidCurve"}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for invalid curve")
	require.ErrorContains(t, err, errInvalidCurve)
	require.ErrorContains(t, err, "InvalidCurve")
}

// TestConfigureTLSAdvanced_CurvePreferences_HybridsNeedTLS13 checks that hybrids alone are rejected
// when maxVersion rules out TLS 1.3, because no handshake could succeed.
func TestConfigureTLSAdvanced_CurvePreferences_HybridsNeedTLS13(t *testing.T) {
	t.Parallel()
	hybrids := []string{"X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024"}

	err := configureTLSAdvanced(&TLS{MaxVersion: tlsVersion12, CurvePreferences: hybrids}, &tls.Config{})
	require.ErrorContains(t, err, errHybridCurvesTLS12)

	for name, cfg := range map[string]*TLS{
		"WithClassicalCurve": {MaxVersion: tlsVersion12, CurvePreferences: append([]string{"X25519"}, hybrids...)},
		"MaxTLS13":           {MaxVersion: tlsVersion13, CurvePreferences: hybrids},
		"NoMaxVersion":       {CurvePreferences: hybrids},
		"NoCurves":           {MaxVersion: tlsVersion12},
	} {
		require.NoError(t, configureTLSAdvanced(cfg, &tls.Config{}), name)
	}
}

// TestConfigureTLSAdvanced_CurvePreferences_EmptyList tests empty curve list is no-op
func TestConfigureTLSAdvanced_CurvePreferences_EmptyList(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{CurvePreferences: []string{}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for empty curves")
	assert.Nil(t, tc.CurvePreferences, "expected CurvePreferences to remain nil")
}

// TestConfigureTLSAdvanced_SessionTicketsDisabled tests session tickets disabled setting
func TestConfigureTLSAdvanced_SessionTicketsDisabled(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{SessionTicketsDisabled: true}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.True(t, tc.SessionTicketsDisabled, "expected SessionTicketsDisabled to be true")
}

// TestConfigureTLSAdvanced_SessionTicketsDisabled_Default tests session tickets default
func TestConfigureTLSAdvanced_SessionTicketsDisabled_Default(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{SessionTicketsDisabled: false}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.False(t, tc.SessionTicketsDisabled, "expected SessionTicketsDisabled to be false")
}

// TestConfigureTLSAdvanced_DynamicRecordSizingDisabled tests dynamic record sizing disabled
func TestConfigureTLSAdvanced_DynamicRecordSizingDisabled(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{DynamicRecordSizingDisabled: true}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.True(t, tc.DynamicRecordSizingDisabled, "expected DynamicRecordSizingDisabled to be true")
}

// TestConfigureTLSAdvanced_NextProtos tests ALPN protocol configuration
func TestConfigureTLSAdvanced_NextProtos(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{NextProtos: []string{"h2", "http/1.1"}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.Equal(t, []string{"h2", "http/1.1"}, tc.NextProtos, "expected NextProtos to be set")
}

// TestConfigureTLSAdvanced_NextProtos_Empty tests empty NextProtos is no-op
func TestConfigureTLSAdvanced_NextProtos_Empty(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{NextProtos: []string{}}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.Nil(t, tc.NextProtos, "expected NextProtos to remain nil")
}

// TestConfigureTLSAdvanced_ServerName tests SNI server name configuration
func TestConfigureTLSAdvanced_ServerName(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{ServerName: "example.com"}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.Equal(t, "example.com", tc.ServerName, "expected ServerName to be set")
}

// TestConfigureTLSAdvanced_ServerName_Empty tests empty ServerName is no-op
func TestConfigureTLSAdvanced_ServerName_Empty(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{ServerName: ""}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.Empty(t, tc.ServerName, "expected ServerName to remain empty")
}

// TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Valid tests session cache creation
func TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Valid(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{ClientSessionCacheCapacity: 100}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.NotNil(t, tc.ClientSessionCache, "expected ClientSessionCache to be set")
}

// TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Zero tests zero capacity is no-op
func TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Zero(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{ClientSessionCacheCapacity: 0}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	assert.Nil(t, tc.ClientSessionCache, "expected ClientSessionCache to remain nil")
}

// TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Negative tests negative capacity is rejected
func TestConfigureTLSAdvanced_ClientSessionCacheCapacity_Negative(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{ClientSessionCacheCapacity: -10}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.Error(t, err, "expected error for negative ClientSessionCacheCapacity")
	require.ErrorContains(t, err, "invalid client session cache capacity")
	require.ErrorContains(t, err, "-10")
}

// TestConfigureTLSAdvanced_DialTimeout_Ignored tests that DialTimeoutSeconds is ignored by configureTLSAdvanced without error.
func TestConfigureTLSAdvanced_DialTimeout_Ignored(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{DialTimeoutSeconds: 30}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error")
	// DialTimeoutSeconds is applied via kgo.DialTimeout in NewAdminClient, not directly in configureTLSAdvanced
	// S// This test only verifies configureTLSAdvanced accepts the field without error.
}

// TestConfigureTLSAdvanced_DialTimeout_Zero_Ignored tests that a zero DialTimeoutSeconds is ignored by configureTLSAdvanced without error.
func TestConfigureTLSAdvanced_DialTimeout_Zero_Ignored(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{DialTimeoutSeconds: 0}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for zero timeout")
	// Zero or negative timeout defaulting is handled by NewAdminClient, not configureTLSAdvanced.
}

// TestConfigureTLSAdvanced_Combined tests multiple TLS options together
func TestConfigureTLSAdvanced_Combined(t *testing.T) {
	t.Parallel()
	tc := &tls.Config{}
	tlsConfig := &TLS{
		MinVersion:                  "TLS12",
		MaxVersion:                  "TLS13",
		CipherSuites:                []string{"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"},
		CurvePreferences:            []string{"X25519"},
		SessionTicketsDisabled:      true,
		DynamicRecordSizingDisabled: false,
		NextProtos:                  []string{"h2"},
		ServerName:                  "example.com",
		ClientSessionCacheCapacity:  50,
	}

	err := configureTLSAdvanced(tlsConfig, tc)
	require.NoError(t, err, "expected no error for combined config")
	assert.EqualValues(t, tls.VersionTLS12, tc.MinVersion)
	assert.EqualValues(t, tls.VersionTLS13, tc.MaxVersion)
	assert.Len(t, tc.CipherSuites, 1)
	assert.Len(t, tc.CurvePreferences, 1)
	assert.True(t, tc.SessionTicketsDisabled)
	assert.False(t, tc.DynamicRecordSizingDisabled)
	assert.Equal(t, []string{"h2"}, tc.NextProtos)
	assert.Equal(t, "example.com", tc.ServerName)
	assert.NotNil(t, tc.ClientSessionCache)
}

func TestNewTLSConfig(t *testing.T) {
	t.Parallel()

	certPEM, _ := generateTestCertificate(t)
	caFile := t.TempDir() + "/ca.crt"
	require.NoError(t, os.WriteFile(caFile, certPEM, 0o600))

	cases := map[string]struct {
		in      *TLS
		wantNil bool
		wantErr string
		check   func(t *testing.T, tc *tls.Config)
	}{
		"NilInput": {wantNil: true},
		"InsecureSkipVerify": {
			in: &TLS{InsecureSkipVerify: true},
			check: func(t *testing.T, tc *tls.Config) {
				assert.True(t, tc.InsecureSkipVerify)
			},
		},
		"CAFromFile": {
			in: &TLS{CACertificateFile: caFile},
			check: func(t *testing.T, tc *tls.Config) {
				assert.NotNil(t, tc.RootCAs)
			},
		},
		"AdvancedOptionsApplied": {
			in: &TLS{MinVersion: tlsVersion13, ServerName: "connect.example"},
			check: func(t *testing.T, tc *tls.Config) {
				assert.Equal(t, uint16(tls.VersionTLS13), tc.MinVersion)
				assert.Equal(t, "connect.example", tc.ServerName)
			},
		},
		"BothClientCertSources": {
			in: &TLS{
				ClientCertificateSecretRef: &ClientCertificateSecretRef{Name: "s", Namespace: "ns"},
				ClientCertificatePath:      &ClientCertificatePath{CertFile: "/c", KeyFile: "/k"},
			},
			wantErr: "cannot specify both",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := NewTLSConfig(context.Background(), tc.in, nil)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			tc.check(t, got)
		})
	}
}

func TestCacheKey(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ca := &corev1.Secret{Name: "ca", Namespace: "ns", Data: map[string][]byte{"ca.crt": []byte("v1")}}
	kube := clientfake.NewClientBuilder().WithObjects(ca).Build()
	caFile := t.TempDir() + "/ca.crt"
	require.NoError(t, os.WriteFile(caFile, []byte("v1"), 0o600))

	creds := []byte(`{"brokers":["b:9092"]}`)
	secretTLS := &TLS{CACertificateSecretRef: &CACertificateSecretRef{Name: "ca", Namespace: "ns"}}
	fileTLS := &TLS{CACertificateFile: caFile}

	secretBefore, err := CacheKey(ctx, creds, secretTLS, kube)
	require.NoError(t, err)
	fileBefore, err := CacheKey(ctx, creds, fileTLS, kube)
	require.NoError(t, err)

	require.NoError(t, kube.Get(ctx, client.ObjectKeyFromObject(ca), ca))
	ca.Labels = map[string]string{"touched": "yes"}
	require.NoError(t, kube.Update(ctx, ca))
	labelled, err := CacheKey(ctx, creds, secretTLS, kube)
	require.NoError(t, err)
	assert.Equal(t, secretBefore, labelled, "a metadata change on the CA Secret must keep the key")

	ca.Data = map[string][]byte{"ca.crt": []byte("rotated")}
	require.NoError(t, kube.Update(ctx, ca))
	secretAfter, err := CacheKey(ctx, creds, secretTLS, kube)
	require.NoError(t, err)
	assert.NotEqual(t, secretBefore, secretAfter, "a changed CA Secret must change the key")

	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(caFile, later, later))
	fileAfter, err := CacheKey(ctx, creds, fileTLS, kube)
	require.NoError(t, err)
	assert.NotEqual(t, fileBefore, fileAfter, "a rewritten CA file must change the key")

	got, err := CacheKey(ctx, creds, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, creds, got)

	missing := &TLS{ClientCertificateSecretRef: &ClientCertificateSecretRef{Name: "missing", Namespace: "ns"}}
	_, err = CacheKey(ctx, creds, missing, kube)
	require.ErrorContains(t, err, "cannot get secret ns/missing")
}
