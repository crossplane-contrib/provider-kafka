# Configuration

The provider reads its Kafka credentials from a JSON document stored in a Kubernetes Secret,
which a `ProviderConfig` or `ClusterProviderConfig` references.
The schema is defined in [config.go](../internal/clients/kafka/config.go).

```json
{
  "brokers": [
    "kafka-dev-controller-0.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092"
  ],
  "sasl": {
    "mechanism": "PLAIN",
    "username": "user1",
    "password": "<your-password>"
  }
}
```

See [providerconfig](../examples/namespaced/providerconfig/) for more credential examples
(SCRAM-SHA-512, AWS MSK IAM, TLS/mTLS, Kafka Connect).

## SASL

`mechanism` is one of `PLAIN`, `SCRAM-SHA-512` or `AWS-MSK-IAM` (case-insensitive).
`PLAIN` and `SCRAM-SHA-512` require `username` and `password`;
`AWS-MSK-IAM` ignores them (see [AWS MSK IAM](#aws-msk-iam)).

## TLS

Enable TLS by adding a `tls` block. Set `insecureSkipVerify: true` to skip server certificate verification.

The `tls` block also accepts these optional fields:

- `minVersion` / `maxVersion`: `TLS12` or `TLS13`. `minVersion` must not be greater than `maxVersion`.
- `cipherSuites`: TLS 1.2 suite names as returned by Go's `tls.CipherSuites()`,
  e.g. `TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256`. TLS 1.3 suites are picked automatically,
  so TLS 1.3 names are rejected, and the list must be empty when `minVersion` is `TLS13`.
- `curvePreferences`: any of `P256`, `P384`, `P521`, `X25519`.
- `serverName`: overrides the hostname used for certificate verification (SNI).
- `dialTimeoutSeconds`: connection timeout, default `10`.
- `clientSessionCacheCapacity`: size of the TLS session cache; `0` (default) disables it.
- `sessionTicketsDisabled`, `dynamicRecordSizingDisabled`, `nextProtos`: passed through to Go's `tls.Config`.

### Custom CA

To verify brokers signed by a private or custom CA, configure one of the supported CA sources:

- `caCertificateSecretRef` - reference a Kubernetes Secret containing the CA certificate.
  By default the provider reads the `ca.crt` field; override the field name with `caField`.

    ```json
    "tls": {
      "caCertificateSecretRef": {
        "name": "kafka-ca",
        "namespace": "kafka-cluster",
        "caField": "ca.crt"
      }
    }
    ```

- `caCertificateFile` - read the CA certificate from a file on disk.
  Useful when the provider Pod has a volume-mounted Secret or ConfigMap.

    ```json
    "tls": {
      "caCertificateFile": "/etc/certs/ca.crt"
    }
    ```

### mTLS

To additionally present a client certificate (mutual TLS), use one of two methods:

- `clientCertificateSecretRef` - reference a Kubernetes Secret containing the certificate and key
  (default fields: `tls.crt` and `tls.key`, compatible with cert-manager).
  Override field names with `certField` and `keyField`.

    ```json
    "tls": {
      "clientCertificateSecretRef": {
        "name": "kafka-client-certs",
        "namespace": "kafka-cluster",
        "certField": "tls.crt",
        "keyField": "tls.key"
      }
    }
    ```

- `clientCertificatePath` - read the certificate and key directly from files on disk.
  Useful when the provider Pod has a volume-mounted Secret or a cert-manager Certificate
  projected into the filesystem.

    ```json
    "tls": {
      "clientCertificatePath": {
        "certFile": "/etc/certs/tls.crt",
        "keyFile": "/etc/certs/tls.key"
      }
    }
    ```

Set only one of the two mTLS options.
Setting both `clientCertificatePath` and `clientCertificateSecretRef` is rejected with an error.

## AWS MSK IAM

When using `aws-msk-iam`, the provider uses the default AWS credential chain (environment variables, IRSA, etc.).
For cross-account access, set `roleArn` to chain an `AssumeRole` call on top of the default credentials.
`aws-msk-iam` always connects over TLS: without a `tls` block the provider uses the system CA pool,
so you only need `tls` for custom settings.

With `roleArn` set, the optional `iamCredentialsExpiryWindow` field controls how early
the cached STS credentials are refreshed **before** they expire (Go `time.Duration` format, e.g. `"5m"`, `"30s"`).
For example, with the default `"5m"` and `AssumeRole`'s 15-minute credential lifetime,
credentials are refreshed at the 10-minute mark. Defaults to `"5m"`, maximum `"15m"`.
Invalid, negative or over-the-maximum values are silently ignored and the default is used instead.
Without `roleArn` the field has no effect.

The IAM role needs at minimum the following permissions to manage topics:

```json
{
  "Action": [
    "kafka-cluster:Connect",
    "kafka-cluster:CreateTopic",
    "kafka-cluster:DeleteTopic",
    "kafka-cluster:DescribeTopic",
    "kafka-cluster:DescribeTopicDynamicConfiguration",
    "kafka-cluster:AlterTopic",
    "kafka-cluster:AlterTopicDynamicConfiguration"
  ],
  "Effect": "Allow",
  "Resource": [
    "arn:aws:kafka:<aws-region>:<aws-account-id>:cluster/<cluster-name>/<cluster-id>",
    "arn:aws:kafka:<aws-region>:<aws-account-id>:topic/<cluster-name>/<cluster-id>/<topic-name>"
  ]
}
```

## Topic config

The provider compares and updates only the keys set in `spec.forProvider.config`.
Broker defaults that the spec doesn't set are left alone; `status.atProvider.config` shows them.

The provider ignores spec keys that the broker doesn't know. A key counts as unknown when the broker leaves it out
of its `DescribeConfigs` response: a typo such as `retention.mss`, a config newer than the broker, or a config that
a newer Kafka removed. The provider skips such keys when it checks for drift and when it updates the topic,
so the rest of the config still reconciles. Kafka 4.0 removed `message.format.version`,
`message.downconversion.enable` and `message.timestamp.difference.max.ms`, so a Topic written for a 3.x cluster
keeps working after the upgrade.

While the spec has unknown keys, the Topic carries the condition `ConfigIgnored=True` with reason `UnknownToBroker`,
and its message lists the keys. Remove them from the spec and the condition turns `False`.

```console
kubectl get topic.topic.kafka.crossplane.io my-topic \
  -o jsonpath='{.status.conditions[?(@.type=="ConfigIgnored")].message}'
```

Creating a topic sends every key, since there is no existing topic config to check against.
A new Topic with an unknown key fails with `INVALID_CONFIG`, and the error names the key.
The same happens when the broker knows a key but rejects its value,
for example `segment.bytes` below 1 MB on Kafka 4.0 and later.

## Provider flags

**Debug logging**: Pass `--debug` (or `-d`) to enable verbose logging for both the controller-runtime
and the Kafka client (franz-go). Without it, the Kafka client logs at warn level.

**Client idle timeout**: The provider caches one Kafka client per set of ProviderConfig credentials
and closes it after `--client-idle-timeout` (env `CLIENT_IDLE_TIMEOUT`, default `10m`) without use.
When a TLS Secret or CA file that the credentials reference changes, the next reconcile builds a new client
with the new certificates. To detect the change, every reconcile reads the referenced TLS Secrets;
with `--enable-secret-cache=false` each of those reads is a request to the API server.

**Reconcile rate and concurrency**: `--max-reconcile-rate` (default `10`) caps reconciles per second across all controllers,
with bursts of up to 10 times that rate. Each reconcile waits for its turn before it runs,
so a resource that keeps failing still backs off exponentially, up to 60s between retries.
`--max-concurrent-reconciles` (default `10`) sets how many resources each controller reconciles at the same time;
a reconcile waiting for its turn counts toward that limit. The provider refuses to start if either value is 0 or less.
