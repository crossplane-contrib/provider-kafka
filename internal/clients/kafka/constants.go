package kafka

import (
	"crypto/tls"
	"time"
)

const (
	defaultIAMCredentialsExpiryWindow = 5 * time.Minute

	// ACL resource types
	ACLResourceTypeTopic           = "Topic"
	ACLResourceTypeGroup           = "Group"
	ACLResourceTypeTransactionalID = "TransactionalID"
	ACLResourceTypeCluster         = "Cluster"
	ACLResourceTypeAny             = "Any"
	ACLResourceTypeUnknown         = "Unknown"

	// ACL operations
	ACLOperationAlterConfigs = "AlterConfigs"
	ACLOperationRead         = "Read"
	ACLOperationWrite        = "Write"
	ACLOperationDescribe     = "Describe"
	ACLOperationAny          = "Any"
	ACLOperationUnknown      = "Unknown"

	// ACL permission and pattern types
	ACLPermissionTypeAllow = "Allow"
	ACLPermissionTypeDeny  = "Deny"
	ACLPatternTypeLiteral  = "Literal"
	ACLPatternTypeAny      = "Any"
	ACLPatternTypeMatch    = "Match"

	// default Secret field names for TLS certificates, like managed by cert-manager
	defaultCACertificateField         = "ca.crt"
	defaultClientCertificateKeyField  = "tls.key"
	defaultClientCertificateCertField = "tls.crt"
	defaultTLSDialTimeoutSeconds      = 10

	tlsVersion12 = "TLS12"
	tlsVersion13 = "TLS13"

	errMissingBrokers                 = "at least one broker address is required"
	errCannotAppendCACert             = "cannot append CA certificate to pool"
	errCannotParse                    = "cannot parse credentials"
	errCannotReadCACertFile           = "cannot read CA cert file"
	errCannotReadCACertSecret         = "cannot read CA cert secret"
	errCannotReadClientCertFile       = "cannot read client cert file"
	errCannotReadClientCertSecret     = "cannot read client cert secret"
	errInvalidCipherSuite             = "invalid cipher suite"
	errInvalidCipherSuiteTLS13        = "cipherSuites cannot be configured in TLS13"
	errInvalidClientSessionCache      = "invalid client session cache capacity: must be >= 0"
	errHybridCurvesTLS12              = "curvePreferences needs P256, P384, P521 or X25519 when maxVersion is TLS12: post-quantum hybrids need TLS 1.3"
	errInvalidCurve                   = "invalid curve preference"
	errInvalidDialTimeout             = "invalid dial timeout: must be >= 0"
	errInvalidTLSVersion              = "invalid TLS version"
	errMissingCACertSecretRefKeys     = "missing CA cert ref secret name or namespace"
	errMissingClientCertFileKeys      = "missing client certificate keyFile or certFile"
	errMissingClientCertSecretRefKeys = "missing client cert ref secret name or namespace"
	errMissingSASLCredentials         = "SASL username and password are required"
	errMissingSASLMechanism           = "SASL mechanism is required"
)

// cipherSuiteMap maps names to the secure cipher suites in tls.CipherSuites(), TLS 1.3 ones included.
var cipherSuiteMap = func() map[string]*tls.CipherSuite {
	m := make(map[string]*tls.CipherSuite)
	for _, cs := range tls.CipherSuites() {
		m[cs.Name] = cs
	}
	return m
}()

// TLS curve preference lookup map
var tlsCurves = map[string]tls.CurveID{
	"P256":   tls.CurveP256,
	"P384":   tls.CurveP384,
	"P521":   tls.CurveP521,
	"X25519": tls.X25519,

	// Post-quantum hybrids, only negotiated in TLS 1.3.
	"X25519MLKEM768":     tls.X25519MLKEM768,
	"SecP256r1MLKEM768":  tls.SecP256r1MLKEM768,
	"SecP384r1MLKEM1024": tls.SecP384r1MLKEM1024,
}

// TLS version lookup map
var tlsVersions = map[string]uint16{
	tlsVersion12: tls.VersionTLS12,
	tlsVersion13: tls.VersionTLS13,
}

// Test constant values used across test files
const (
	TestACLName      = "acl1"
	TestACLPrincipal = "User:Ken"
	TestTopicName1   = "testTopic-1"
)
