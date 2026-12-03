# provider-kafka

`provider-kafka` is a [Crossplane](https://crossplane.io/) Provider that is used to
manage [Kafka](https://kafka.apache.org/) resources.

## Usage

1. Create a provider secret containing a json like the following, see expected
  schema [here](internal/clients/kafka/config.go):

    ```json
    {
      "brokers":[
        "kafka-dev-controller-0.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092",
        "kafka-dev-controller-1.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092",
        "kafka-dev-controller-2.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092"
       ],
       "sasl":{
         "mechanism":"PLAIN",
         "username":"user1",
         "password":"<your-password>"
       }
    }
    ```

    See [providerconfig](examples/namespaced/providerconfig/) for more credential examples
    (SCRAM-SHA-512, AWS MSK IAM, TLS/mTLS).

    **Debug logging**: Pass `--debug` (or `-d`) to enable verbose logging for both
    the controller-runtime and the Kafka client (franz-go). Without it, the Kafka
    client logs at warn level.

    **Client idle timeout**: The provider caches one Kafka client per set of
    ProviderConfig credentials and closes it after `--client-idle-timeout`
    (env `CLIENT_IDLE_TIMEOUT`, default `10m`) without use. When a TLS Secret or
    CA file that the credentials reference changes, the next reconcile builds a
    new client with the new certificates. To detect the change, every reconcile
    reads the referenced TLS Secrets; with `--enable-secret-cache=false` each of
    those reads is a request to the API server.

    **TLS**: Enable TLS by adding a `tls` block. Set `insecureSkipVerify: true` to
    skip server certificate verification.

    **Custom CA**: To verify brokers signed by a private or custom CA, configure
    one of the supported CA sources:

    - `caCertificateSecretRef` - reference a Kubernetes Secret containing the CA
      certificate. By default the provider reads the `ca.crt` field; override the
      field name with `caField`.

        ```json
        "tls": {
          "caCertificateSecretRef": {
            "name": "kafka-ca",
            "namespace": "kafka-cluster",
            "caField": "ca.crt"
          }
        }
        ```

    - `caCertificateFile` - read the CA certificate from a file on disk. Useful
      when the provider Pod has a volume-mounted Secret or ConfigMap.

        ```json
        "tls": {
          "caCertificateFile": "/etc/certs/ca.crt"
        }
        ```

    **mTLS**: To additionally present a client certificate (mutual TLS), use one
    of two methods:

    - `clientCertificateSecretRef` - reference a Kubernetes Secret containing the
    certificate and key (default fields: `tls.crt` and `tls.key`, compatible with
    cert-manager). Override field names with `certField` and `keyField`.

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

    - `clientCertificatePath` — read the certificate and key directly from files
      on disk. Useful when the provider Pod has a volume-mounted Secret or a
      cert-manager Certificate projected into the filesystem.

        ```json
        "tls": {
          "clientCertificatePath": {
            "certFile": "/etc/certs/tls.crt",
            "keyFile": "/etc/certs/tls.key"
          }
        }
        ```

    Both mTLS options may be configured, but they are not combined in the same
    TLS handshake. If `clientCertificatePath` is set, it takes precedence over
    `clientCertificateSecretRef` and its certificate/key will be used. Otherwise,
    the certificate/key from `clientCertificateSecretRef` will be used.

    **AWS MSK IAM**: When using `aws-msk-iam`, the provider uses the default AWS
    credential chain (environment variables, IRSA, etc.). For cross-account
    access, set `roleArn` to chain an `AssumeRole` call on top of the default
    credentials.

    The optional `iamCredentialsExpiryWindow` field controls how early cached STS
    credentials are refreshed **before** they expire (Go `time.Duration`
    format, e.g. `"5m"`, `"30s"`). For example, with the default `"5m"` and
    `AssumeRole`'s 15-minute credential lifetime, credentials are refreshed at
    the 10-minute mark. Defaults to `"5m"`, maximum `"15m"`. Values that are
    invalid or exceed the maximum are silently ignored and the default is used
    instead.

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

2. Create a k8s secret containing above config:

    ```console
    kubectl -n crossplane-system create secret generic kafka-creds --from-file=credentials=kc.json
    ```

3. Create a `ProviderConfig`, see [providerconfig examples](examples/namespaced/providerconfig/).

4. Create a managed resource, see [topic](examples/namespaced/topic/), [acl](examples/namespaced/acl/), and [user](examples/namespaced/user/) for examples.

### Managing Kafka SCRAM Users

The `User` resource provisions a Kafka SCRAM user and writes a connection Secret
containing `username`, `password`, and `brokers` so applications have a single
source of truth for Kafka credentials.

```yaml
apiVersion: user.kafka.m.crossplane.io/v1alpha1
kind: User
metadata:
  name: sample-user
  namespace: kafka-cluster
  annotations:
    crossplane.io/external-name: alice
spec:
  forProvider:
    mechanisms:
      - SCRAM-SHA-512
  writeConnectionSecretToRef:
    name: alice-kafka-credentials
  providerConfigRef:
    name: default
    kind: ClusterProviderConfig
```

The controller auto-generates a secure random password and persists it in the
output Secret. To supply your own password, set `spec.forProvider.passwordSecretRef`
to reference an existing Secret:

```yaml
spec:
  forProvider:
    mechanisms:
      - SCRAM-SHA-512
    passwordSecretRef:
      name: alice-password
      key: password
```

The output Secret contains:

| Key | Value |
|-----|-------|
| `username` | Kafka username (from `crossplane.io/external-name`) |
| `password` | The user's password |
| `brokers` | Comma-separated broker addresses from the ProviderConfig |

Cluster-scoped `User` resources are available under `user.kafka.crossplane.io/v1alpha1`.
See [cluster user examples](examples/cluster/user/v1alpha1/) and
[namespaced user examples](examples/namespaced/user/v1alpha1/) for complete manifests.

### Managing Kafka Connect connectors

The `Connector` resource manages connectors on an existing, self-managed Kafka
Connect cluster through the Connect REST API.
The provider does not deploy Connect workers; use Strimzi, a Helm chart or your own deployment for that.
For AWS MSK Connect, use the `kafkaconnect` group of [provider-upjet-aws](https://github.com/crossplane-contrib/provider-upjet-aws).

Add a `connect` block to the provider secret. `basicAuth` and `tls` are optional,
and `tls` accepts the same options as the broker `tls` block.
A secret with only a `connect` block is enough for Connector resources.
The Connect credentials need access to `GET /connectors`.
When Connect answers 404 for a connector, the provider lists the connectors to confirm
that `url` reaches the Connect API before it treats the connector as missing.

```json
"connect": {
  "url": "https://connect-api.kafka-cluster.svc:8083",
  "basicAuth": { "username": "connect-admin", "password": "<your-password>" }
}
```

```yaml
apiVersion: kafka.m.crossplane.io/v1alpha1
kind: Connector
metadata:
  name: sample-connector
  namespace: kafka-cluster
  annotations:
    crossplane.io/external-name: heartbeat
spec:
  forProvider:
    class: org.apache.kafka.connect.mirror.MirrorHeartbeatConnector
    tasksMax: 1
    state: running
    config:
      source.cluster.alias: source
      target.cluster.alias: target
  providerConfigRef:
    name: default
    kind: ClusterProviderConfig
```

Set `connector.class`, `tasks.max` and the connector name through `class`,
`tasksMax` and the external name; the API rejects them inside `config`.
`state` is `running` (the default), `paused` or `stopped`. The resource is
Ready when the connector and all of its tasks are in that state, and
`status.atProvider` lists the connector and task states. `stopped` needs
Kafka Connect 3.5 or later.

Kafka Connect validates the config on every create and update, and some connectors,
such as Debezium and JDBC, connect to their external system to do it.
One Connector reconcile may take up to 3 minutes.

The provider does not restart failed connectors or tasks.
The resource stays not Ready until you restart them through the Connect REST API
(`POST /connectors/{name}/restart`).

Kafka Connect returns connector configs in plain text, and the `config` map is
stored in plain text in the Kubernetes API. Keep credentials out of it by
enabling a [config provider](https://kafka.apache.org/documentation/#config_providers)
on the Connect workers and referencing it, for example
`${file:/opt/kafka/secrets/db.properties:password}`.

The provider reverts changes made to a connector outside Kubernetes on the
next poll. Namespaced Connectors in different namespaces that share a Connect
cluster and an external name manage the same connector, so give each one a
unique external name.

### Importing existing resources

You can import existing resources into Crossplane by using the `Observe` management policy.

To import an existing topic, set the `crossplane.io/external-name` annotation to
the topic name as follows:

```yaml
apiVersion: topic.kafka.m.crossplane.io/v1alpha1
kind: Topic
metadata:
  name: imported-topic
  annotations:
    crossplane.io/external-name: cluster-sample-topic
spec:
  managementPolicies:
    - Observe
  forProvider:
    replicationFactor: 3
    partitions: 6
  providerConfigRef:
    name: default
    kind: ClusterProviderConfig
```

The provider will observe the topic and populate `status.atProvider` with the
actual state without making any changes to the Kafka cluster.

To import an existing SCRAM user, provide the known password via `passwordSecretRef`
so the controller can populate the output Secret without resetting credentials:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: alice-existing-password
  namespace: kafka-cluster
type: Opaque
stringData:
  password: "the-existing-password"
---
apiVersion: user.kafka.m.crossplane.io/v1alpha1
kind: User
metadata:
  name: imported-user
  namespace: kafka-cluster
  annotations:
    crossplane.io/external-name: alice
spec:
  managementPolicies:
    - Observe
  forProvider:
    mechanisms:
      - SCRAM-SHA-512
    passwordSecretRef:
      name: alice-existing-password
      key: password
  writeConnectionSecretToRef:
    name: alice-kafka-credentials
  providerConfigRef:
    name: default
    kind: ClusterProviderConfig
```

> **Note**: Importing ACLs via `Observe` is not supported. Kafka ACLs don't have
> a unique identifier — they are identified by the full combination of their
> fields (resource name, type, principal, host, operation, permission type, and
> pattern type), making observe-only imports impractical.
>
> **Note**: Importing `User` resources requires a `passwordSecretRef`. The Kafka
> SCRAM API does not expose stored password hashes, so the password in the output
> Secret cannot be reconstructed from observed state. When `passwordSecretRef` is
> set, the controller reads the password from that Secret during `Observe` and
> writes it to the output Secret — no credential rotation occurs.

## Development

Usually the only command you may need to run is:

`make review`

For more detailed development instructions, continue reading below.

### Setting up a Development Kafka Cluster

The following instructions will setup a development environment where you will have a locally running Kafka
installation (SASL-Plain enabled). To change the configuration of your instance further, please see available helm
parameters [here](https://github.com/bitnami/charts/tree/master/bitnami/kafka/#installing-the-chart).

> steps 1-5 can be done with `make test`

1. (Optional) Create a local [kind](https://kind.sigs.k8s.io/) cluster unless you want to develop against an existing
   k8s cluster.

   > Or simply run: `make kind-setup` or `make integration-tests.init` for steps 1-2.

2. Run `make kind-kafka-setup` or manually as follows:

    Install the [Kafka helm chart](https://bitnami.com/stack/kafka/helm):

    ```shell
    helm repo add bitnami https://charts.bitnami.com/bitnami
    helm repo update bitnami
    helm upgrade --install kafka-dev -n kafka-cluster bitnami/kafka \
      --create-namespace \
      --version 32.4.3 \
      --set image.repository=bitnamilegacy/kafka \
      --set auth.clientProtocol=sasl \
      --set deleteTopicEnable=true \
      --set authorizerClassName="kafka.security.authorizer.AclAuthorizer" \
      --set controller.replicaCount=1 \
      --wait
    ```

    Username is `user1`, obtain password using the following:

    ```shell
    export KAFKA_PASSWORD=$(kubectl get secret kafka-dev-user-passwords -oyaml | yq '.data.client-passwords | @base64d')
    ```

    Create the Kubernetes secret to be used by the `ProviderConfig` with:

    ```shell
    cat <<EOF > /tmp/creds.json
    {
      "brokers": [
          "kafka-dev-controller-headless.kafka-cluster.svc:9092"
      ],
      "sasl": {
          "mechanism": "PLAIN",
          "username": "user1",
          "password": "${KAFKA_PASSWORD}"
      }
    }
    EOF

    kubectl -n kafka-cluster create secret generic kafka-creds \
      --from-file=credentials=/tmp/creds.json
    ```

3. Install [kubefwd](https://github.com/txn2/kubefwd#os).

4. Run `kubefwd` for `kafka-cluster` namespace which will make internal k8s services locally accessible:

    ```console
    sudo kubefwd svc -n kafka-cluster -c ~/.kube/config
    ```

5. To run tests, use the `KAFKA_PASSWORD` environment variable from step 2

6. (optional) Install the [kafka cli](https://github.com/twmb/kcl) and:

    1. Create a config file for the client with:

        ```shell
        cat <<EOF > ~/.kcl/config.toml
        seed_brokers = ["kafka-dev-controller-0.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092","kafka-dev-controller-1.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092","kafka-dev-controller-2.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092"]
        timeout_ms = 10000
        [sasl]
        method = "plain"
        user = "user1"
        pass = "${KAFKA_PASSWORD}"
        EOF
        ```

    2. Verify that cli could talk to the Kafka cluster:

        ```shell
        export  KCL_CONFIG_DIR=~/.kcl
        
        kcl metadata --all
        ```

7. (optional) or deploy [RedPanda console](https://github.com/redpanda-data/console) with:

    ```shell
    kubectl create -f - <<EOF
    apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: rp-console
    spec:
      replicas: 1
      selector:
        matchLabels:
          app: rp-console
      template:
        metadata:
          labels:
          app: rp-console
        spec:
          containers:
            - name: rp-console
              image: docker.redpanda.com/redpandadata/console:latest
              ports:
                - containerPort: 8001
              env:
                - name: KAFKA_TLS_ENABLED
                  value: "false"
                - name: KAFKA_SASL_ENABLED
                  value: "true"
                - name: KAFKA_SASL_USERNAME
                  value: user1
                - name: KAFKA_SASL_PASSWORD
                  value: ${KAFKA_PASSWORD}
                - name: KAFKA_BROKERS
                  value: kafka-dev-controller-headless.kafka-cluster.svc:9092
    EOF
    ```

### Building and Running the provider locally

Run against a Kubernetes cluster:

```yaml
# Install CRD and run provider locally (out-of-cluster)
make dev

# Create a ProviderConfig pointing to the local Kafka cluster
kubectl apply -f - <<EOF
apiVersion: kafka.m.crossplane.io/v1alpha1
kind: ClusterProviderConfig
metadata:
  name: default
spec:
  credentials:
    secretRef:
      key: credentials
      name: kafka-creds
      namespace: kafka-cluster
    source: Secret
EOF
```

### Building and deploying the provider in-cluster

Build the provider image and deploy it as a Crossplane Provider package in the
kind cluster:

```console
make local-deploy
```

Build package:

```console
make build
```

Build image:

```console
make image
```

Push image:

```console
make push
```