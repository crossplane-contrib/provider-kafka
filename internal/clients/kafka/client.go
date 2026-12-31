package kafka

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	kaws "github.com/twmb/franz-go/pkg/sasl/aws"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// LogLevel controls the franz-go client log verbosity.
// Set before starting controllers; defaults to LogLevelWarn.
var LogLevel = kgo.LogLevelWarn

// BrokerConnectionTimeout is how long a connection attempt to a broker may take, unless tls.dialTimeoutSeconds is set.
// Set from --broker-connection-timeout.
var BrokerConnectionTimeout = 10 * time.Second

// NewAdminClient creates a new AdminClient with supplied credentials
func NewAdminClient(ctx context.Context, data []byte, kube client.Client) (*kadm.Client, error) { // nolint: gocyclo
	kc := Config{}

	if err := json.Unmarshal(data, &kc); err != nil {
		return nil, fmt.Errorf("%s: %w", errCannotParse, err)
	}

	if len(kc.Brokers) == 0 {
		return nil, errors.New(errMissingBrokers)
	}

	// Validate TLS configuration if provided
	if kc.TLS != nil && kc.TLS.DialTimeoutSeconds < 0 {
		return nil, fmt.Errorf("%s (received: %d)", errInvalidDialTimeout, kc.TLS.DialTimeoutSeconds)
	}

	// Validate SASL configuration if provided
	if kc.SASL != nil {
		if kc.SASL.Mechanism == "" {
			return nil, errors.New(errMissingSASLMechanism)
		}
		// AWS MSK IAM uses IAM credentials, not username/password
		if !strings.EqualFold(kc.SASL.Mechanism, "aws-msk-iam") {
			if kc.SASL.Username == "" || kc.SASL.Password == "" {
				return nil, errors.New(errMissingSASLCredentials)
			}
		}
	}

	opts := []kgo.Opt{
		kgo.SeedBrokers(kc.Brokers...),
		kgo.WithLogger(kgo.BasicLogger(os.Stdout, LogLevel, nil)),
	}

	if kc.SASL != nil {
		var (
			mechanism sasl.Mechanism
			err       error
		)
		switch name := kc.SASL.Mechanism; strings.ToLower(name) {
		case "plain":
			mechanism = plain.Auth{
				User: kc.SASL.Username,
				Pass: kc.SASL.Password,
			}.AsMechanism()
		case "aws-msk-iam":
			mechanism, err = newAwsMskIamMechanism(ctx, kc.SASL)
			if err != nil {
				return nil, err
			}
		case "scram-sha-512":
			mechanism = scram.Auth{
				User: kc.SASL.Username,
				Pass: kc.SASL.Password,
			}.AsSha512Mechanism()
		default:
			return nil, fmt.Errorf("SASL mechanism %q not supported, only PLAIN / SCRAM-SHA-512 / AWS-MSK-IAM are supported for now", kc.SASL.Mechanism)
		}
		opts = append(opts, kgo.SASL(mechanism))
	}

	dialTimeout := BrokerConnectionTimeout
	if kc.TLS != nil && kc.TLS.DialTimeoutSeconds > 0 {
		dialTimeout = time.Duration(kc.TLS.DialTimeoutSeconds) * time.Second
	}
	opts = append(opts, kgo.DialTimeout(dialTimeout))

	isAwsMskIam := kc.SASL != nil && strings.EqualFold(kc.SASL.Mechanism, "aws-msk-iam")

	// Configure TLS
	if kc.TLS != nil {
		tc, err := NewTLSConfig(ctx, kc.TLS, kube)
		if err != nil {
			return nil, err
		}
		opts = append(opts, kgo.DialTLSConfig(tc))
	} else if isAwsMskIam {
		// AWS-MSK-IAM requires TLS; enable with default config
		opts = append(opts, kgo.DialTLS())
	}

	c, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	return kadm.NewClient(c), nil
}

// NewTLSConfig builds a *tls.Config from t. It returns nil when t is nil.
func NewTLSConfig(ctx context.Context, t *TLS, kube client.Client) (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}
	tc := &tls.Config{InsecureSkipVerify: t.InsecureSkipVerify} //nolint:gosec // user opt-in
	if err := configureClientCertificate(ctx, t, kube, tc); err != nil {
		return nil, err
	}
	if err := configureTLSAdvanced(t, tc); err != nil {
		return nil, err
	}
	return tc, nil
}

// CacheKey returns the client cache key for the provider credentials creds
// and the tls block t that the client uses. It adds a hash of the Secrets
// and the modification time of the CA file that t references,
// so rotating either gives a new client.
func CacheKey(ctx context.Context, creds []byte, t *TLS, kube client.Client) ([]byte, error) {
	v, err := tlsKey(ctx, t, kube)
	if err != nil {
		return nil, err
	}
	return slices.Concat(creds, v), nil
}

// tlsKey returns a hash of the data in the Secrets t references
// and the modification time of its CA file.
func tlsKey(ctx context.Context, t *TLS, kube client.Client) ([]byte, error) {
	if t == nil {
		return nil, nil
	}
	var out []byte
	if t.CACertificateFile != "" {
		// NewTLSConfig reports a missing CA file with a clearer error.
		if fi, err := os.Stat(t.CACertificateFile); err == nil {
			out = fmt.Appendf(out, "%s=%d;", t.CACertificateFile, fi.ModTime().UnixNano())
		}
	}

	var refs []types.NamespacedName
	if r := t.ClientCertificateSecretRef; r != nil {
		refs = append(refs, types.NamespacedName{Namespace: r.Namespace, Name: r.Name})
	}
	if r := t.CACertificateSecretRef; r != nil {
		refs = append(refs, types.NamespacedName{Namespace: r.Namespace, Name: r.Name})
	}
	for _, ref := range refs {
		// NewTLSConfig reports incomplete refs with a clearer error.
		if ref.Name == "" || ref.Namespace == "" {
			continue
		}
		s := &corev1.Secret{}
		if err := kube.Get(ctx, ref, s); err != nil {
			return nil, fmt.Errorf("cannot get secret %s: %w", ref, err)
		}
		out = fmt.Appendf(out, "%s=%x;", ref, dataHash(s.Data))
	}
	return out, nil
}

// dataHash returns a hash of a Secret's data. The cache key uses it in place of
// the resourceVersion, so a label or annotation change on the Secret keeps the client.
func dataHash(data map[string][]byte) [sha256.Size]byte {
	var b []byte
	for _, k := range slices.Sorted(maps.Keys(data)) {
		b = fmt.Appendf(b, "%s=%d:%s;", k, len(data[k]), data[k])
	}
	return sha256.Sum256(b)
}

// configureClientCertificate sets up client certificate authentication in the TLS config,
// supporting both Kubernetes Secret references and on-disk file paths.
func configureClientCertificate(ctx context.Context, t *TLS, kube client.Client, tc *tls.Config) error {
	// Validate that both clientCertificateSecretRef and clientCertificatePath are not both set.
	// In Go TLS, GetClientCertificate (used for file-based certs) takes precedence over Certificates (used for secret-based certs),
	// so setting both would silently ignore the secret-based certificate.
	if t.ClientCertificateSecretRef != nil && t.ClientCertificatePath != nil {
		return errors.New("cannot specify both clientCertificateSecretRef and clientCertificatePath: " +
			"use clientCertificateSecretRef for static certs or clientCertificatePath for certificates with rotation support")
	}

	if err := configureSecretRefCertificate(ctx, t.ClientCertificateSecretRef, kube, tc); err != nil {
		return err
	}
	if err := configureFilePathCertificate(t.ClientCertificatePath, tc); err != nil {
		return err
	}
	if err := configureCACertificateSecretRef(ctx, t.CACertificateSecretRef, kube, tc); err != nil {
		return err
	}
	return configureCACertificateFile(t.CACertificateFile, tc)
}

// configureSecretRefCertificate loads a client certificate key pair from a Kubernetes Secret
// and appends it to the TLS config.
func configureSecretRefCertificate(ctx context.Context, sr *ClientCertificateSecretRef, kube client.Client, tc *tls.Config) error {
	if sr == nil {
		return nil
	}
	if sr.Name == "" || sr.Namespace == "" {
		return errors.New(errMissingClientCertSecretRefKeys)
	}

	secret := &corev1.Secret{}
	if err := kube.Get(ctx, types.NamespacedName{Namespace: sr.Namespace, Name: sr.Name}, secret); err != nil {
		return fmt.Errorf("%s: %w", errCannotReadClientCertSecret, err)
	}

	kf := valueOrDefault(sr.KeyField, defaultClientCertificateKeyField)
	cf := valueOrDefault(sr.CertField, defaultClientCertificateCertField)

	certPEM, certOk := secret.Data[cf]

	if !certOk || len(certPEM) == 0 {
		return fmt.Errorf("missing or empty client certificate field %q in secret %s/%s", cf, sr.Namespace, sr.Name)
	}

	keyPEM, keyOk := secret.Data[kf]

	if !keyOk || len(keyPEM) == 0 {
		return fmt.Errorf("missing or empty client certificate key field %q in secret %s/%s", kf, sr.Namespace, sr.Name)
	}

	kp, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("invalid key pair, using fields %q/%q from secret %q in namespace %q: %w",
			cf, kf, sr.Name, sr.Namespace, err)
	}

	tc.Certificates = append(tc.Certificates, kp)
	return nil
}

// configureFilePathCertificate sets up TLS client certificate from on-disk files with
// automatic rotation support via the GetClientCertificate callback.
func configureFilePathCertificate(fr *ClientCertificatePath, tc *tls.Config) error {
	if fr == nil {
		return nil
	}
	if fr.KeyFile == "" || fr.CertFile == "" {
		return errors.New(errMissingClientCertFileKeys)
	}

	// Validate files exist and form valid key pair on initial load
	if err := validateClientCertificatePath(fr); err != nil {
		return err
	}

	// Use GetClientCertificate callback to support certificate rotation.
	// This allows certificates mounted via cert-manager or CSI to be reloaded
	// on each TLS handshake without restarting the provider.
	tc.GetClientCertificate = func(cri *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return loadClientCertificate(fr)
	}

	return nil
}

// newAwsMskIamMechanism builds a SASL mechanism for AWS MSK IAM authentication.
// AWS config and credentials cache are constructed once and captured by the
// returned closure, so they persist across SASL handshakes for the lifetime
// of the Kafka client. When a roleArn is configured, credentials are fetched
// via chained AssumeRole with a configurable early-refresh window
// (IAMCredentialsExpiryWindow) to avoid latency spikes at expiry.
func newAwsMskIamMechanism(ctx context.Context, saslCfg *SASL) (sasl.Mechanism, error) {
	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot load AWS config: %w", err)
	}
	creds := awsCfg.Credentials
	if saslCfg.RoleArn != "" {
		provider := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(awsCfg), saslCfg.RoleArn,
			func(o *stscreds.AssumeRoleOptions) {
				o.RoleSessionName = "crossplane-provider-kafka"
			})
		expiryWindow := defaultIAMCredentialsExpiryWindow
		if saslCfg.IAMCredentialsExpiryWindow != "" {
			if d, err := time.ParseDuration(saslCfg.IAMCredentialsExpiryWindow); err == nil && d >= 0 && d <= 15*time.Minute {
				expiryWindow = d
			}
		}
		creds = aws.NewCredentialsCache(provider,
			func(o *aws.CredentialsCacheOptions) {
				o.ExpiryWindow = expiryWindow
			})
	}
	return kaws.ManagedStreamingIAM(func(ctx context.Context) (kaws.Auth, error) {
		v, err := creds.Retrieve(ctx)
		if err != nil {
			return kaws.Auth{}, err
		}
		return kaws.Auth{
			AccessKey:    v.AccessKeyID,
			SecretKey:    v.SecretAccessKey,
			SessionToken: v.SessionToken,
			UserAgent:    "crossplane-provider-kafka",
		}, nil
	}), nil
}

// validateClientCertificatePath checks that cert and key files can be read and form a valid pair.
func validateClientCertificatePath(fr *ClientCertificatePath) error {
	certPEM, err := os.ReadFile(fr.CertFile)
	if err != nil {
		return fmt.Errorf("%s %q: %w", errCannotReadClientCertFile, fr.CertFile, err)
	}
	keyPEM, err := os.ReadFile(fr.KeyFile)
	if err != nil {
		return fmt.Errorf("%s %q: %w", errCannotReadClientCertFile, fr.KeyFile, err)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("invalid key pair, using cert file %q and key file %q: %w",
			fr.CertFile, fr.KeyFile, err)
	}
	return nil
}

// loadClientCertificate reads a certificate key pair from disk, called on each TLS handshake
// to support certificate rotation without restart.
func loadClientCertificate(fr *ClientCertificatePath) (*tls.Certificate, error) {
	certPEM, err := os.ReadFile(fr.CertFile)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", errCannotReadClientCertFile, fr.CertFile, err)
	}
	keyPEM, err := os.ReadFile(fr.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", errCannotReadClientCertFile, fr.KeyFile, err)
	}

	kp, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("invalid key pair, using cert file %q and key file %q: %w",
			fr.CertFile, fr.KeyFile, err)
	}
	return &kp, nil
}

// configureCACertificateSecretRef loads a CA certificate from a Kubernetes Secret and appends
// it to the TLS root CA pool.
func configureCACertificateSecretRef(ctx context.Context, sr *CACertificateSecretRef, kube client.Client, tc *tls.Config) error {
	if sr == nil {
		return nil
	}
	if sr.Name == "" || sr.Namespace == "" {
		return errors.New(errMissingCACertSecretRefKeys)
	}

	secret := &corev1.Secret{}
	if err := kube.Get(ctx, types.NamespacedName{Namespace: sr.Namespace, Name: sr.Name}, secret); err != nil {
		return fmt.Errorf("%s: %w", errCannotReadCACertSecret, err)
	}

	field := valueOrDefault(sr.CAField, defaultCACertificateField)
	caPEM, ok := secret.Data[field]
	if !ok || len(caPEM) == 0 {
		return fmt.Errorf("missing or empty CA certificate field %q in secret %s/%s", field, sr.Namespace, sr.Name)
	}
	return appendCACert(caPEM, tc)
}

// configureCACertificateFile loads a CA certificate from a file path and appends it to the
// TLS root CA pool.
func configureCACertificateFile(caFile string, tc *tls.Config) error {
	if caFile == "" {
		return nil
	}

	caPEM, err := os.ReadFile(caFile) //nolint:gosec
	if err != nil {
		return fmt.Errorf("%s %q: %w", errCannotReadCACertFile, caFile, err)
	}

	return appendCACert(caPEM, tc)
}

// appendCACert appends a PEM-encoded CA certificate to the TLS root CA pool,
// initializing from system roots if the pool does not yet exist.
func appendCACert(caPEM []byte, tc *tls.Config) error {
	var pool *x509.CertPool

	// Reuse existing pool if already initialized
	if tc.RootCAs != nil {
		pool = tc.RootCAs
	} else {
		// Initialize from system roots if available
		var err error
		pool, err = x509.SystemCertPool()
		if err != nil {
			// Fallback to empty pool if system roots unavailable
			pool = x509.NewCertPool()
		}
	}

	if !pool.AppendCertsFromPEM(caPEM) {
		return errors.New(errCannotAppendCACert)
	}
	tc.RootCAs = pool
	return nil
}

// Helper method to return default if value string is empty.
func valueOrDefault(value, defaultValue string) string {
	if value != "" {
		return value
	}
	return defaultValue
}

// configureTLSVersions sets MinVersion and MaxVersion constraints
func configureTLSVersions(t *TLS, tc *tls.Config) error {
	if t.MinVersion != "" {
		version, ok := tlsVersions[t.MinVersion]
		if !ok {
			return fmt.Errorf("%s %q: valid values are TLS12, TLS13", errInvalidTLSVersion, t.MinVersion)
		}
		tc.MinVersion = version
	}

	if t.MaxVersion != "" {
		version, ok := tlsVersions[t.MaxVersion]
		if !ok {
			return fmt.Errorf("%s %q: valid values are TLS12, TLS13", errInvalidTLSVersion, t.MaxVersion)
		}
		tc.MaxVersion = version
	}

	// Validate that MinVersion <= MaxVersion when both are set
	if tc.MinVersion != 0 && tc.MaxVersion != 0 && tc.MinVersion > tc.MaxVersion {
		return fmt.Errorf("TLS MinVersion (%q) cannot be greater than MaxVersion (%q)", t.MinVersion, t.MaxVersion)
	}

	return nil
}

// configureCipherSuites sets the allowed cipher suites
func configureCipherSuites(t *TLS, tc *tls.Config) error {
	if len(t.CipherSuites) > 0 {
		// Check if MinVersion forces TLS 1.3 only (making CipherSuites ineffective)
		if tc.MinVersion == tls.VersionTLS13 {
			return errors.New(errInvalidCipherSuiteTLS13)
		}

		suites := make([]uint16, 0, len(t.CipherSuites))
		for _, name := range t.CipherSuites {
			suite, ok := cipherSuiteMap[name]
			if !ok {
				return fmt.Errorf("%s %q: valid values are from tls.CipherSuites() (TLS 1.0-1.2 only)", errInvalidCipherSuite, name)
			}
			// TLS 1.3 suites cannot be configured in Go
			if !slices.Contains(suite.SupportedVersions, tls.VersionTLS12) {
				return fmt.Errorf("%s %q: TLS 1.3 cipher suites are not configurable in Go; they are automatically selected based on protocol negotiation", errInvalidCipherSuite, name)
			}
			suites = append(suites, suite.ID)
		}
		tc.CipherSuites = suites
	}
	return nil
}

// configureCurvePreferences sets the elliptic curve preferences
func configureCurvePreferences(t *TLS, tc *tls.Config) error {
	if len(t.CurvePreferences) > 0 {
		curves := make([]tls.CurveID, 0, len(t.CurvePreferences))
		for _, name := range t.CurvePreferences {
			curve, ok := tlsCurves[name]
			if !ok {
				return fmt.Errorf("%s %q: valid values are P256, P384, P521, X25519, "+
					"X25519MLKEM768, SecP256r1MLKEM768, SecP384r1MLKEM1024", errInvalidCurve, name)
			}
			curves = append(curves, curve)
		}
		// TLS 1.2 cannot negotiate the hybrids, so without a classical curve every handshake would fail.
		isClassical := func(name string) bool { return !strings.Contains(name, "MLKEM") }
		if tc.MaxVersion == tls.VersionTLS12 && !slices.ContainsFunc(t.CurvePreferences, isClassical) {
			return errors.New(errHybridCurvesTLS12)
		}
		tc.CurvePreferences = curves
	}
	return nil
}

// configureTLSAdvanced configures advanced TLS options in the tls.Config
func configureTLSAdvanced(t *TLS, tc *tls.Config) error {
	if t == nil {
		return nil
	}

	if err := configureTLSVersions(t, tc); err != nil {
		return err
	}

	if err := configureCipherSuites(t, tc); err != nil {
		return err
	}

	if err := configureCurvePreferences(t, tc); err != nil {
		return err
	}

	// Configure session ticket handling
	tc.SessionTicketsDisabled = t.SessionTicketsDisabled

	// Configure dynamic record sizing
	tc.DynamicRecordSizingDisabled = t.DynamicRecordSizingDisabled

	// Configure ALPN protocols
	if len(t.NextProtos) > 0 {
		tc.NextProtos = t.NextProtos
	}

	// Configure SNI server name
	if t.ServerName != "" {
		tc.ServerName = t.ServerName
	}

	// Configure session cache
	if t.ClientSessionCacheCapacity < 0 {
		return fmt.Errorf("%s (received: %d)", errInvalidClientSessionCache, t.ClientSessionCacheCapacity)
	}
	if t.ClientSessionCacheCapacity > 0 {
		tc.ClientSessionCache = tls.NewLRUClientSessionCache(t.ClientSessionCacheCapacity)
	}

	return nil
}
