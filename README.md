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

    See [docs/configuration.md](docs/configuration.md) for SASL mechanisms, TLS and mTLS,
    AWS MSK IAM and provider flags, and [providerconfig](examples/namespaced/providerconfig/)
    for more credential examples.

2. Create a k8s secret containing above config:

    ```console
    kubectl -n kafka-cluster create secret generic kafka-creds --from-file=credentials=kc.json
    ```

3. Create a `ProviderConfig`, see [providerconfig examples](examples/namespaced/providerconfig/).

4. Create a managed resource, see [topic](examples/namespaced/topic/), [acl](examples/namespaced/acl/),
   and [user](examples/namespaced/user/) for examples.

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

To rotate the password, change it in that Secret. The provider sets it in Kafka on the
next poll, then updates the output Secret.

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

> **Note**: Config values already set on the topic but missing from
> `spec.forProvider.config` are left alone, even after you allow updates, and the
> Topic still reports as up to date. You can see them in `status.atProvider.config`.
> To manage one, add it to the spec. If you remove it from the spec later, it goes
> back to the broker default, not to the value it had before the import.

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

Usually the only command you need to run is `make review`.
See [DEVELOPMENT.md](DEVELOPMENT.md) for setting up a local Kafka cluster and building the provider.

## Report a Bug

For filing bugs, suggesting improvements, or requesting new features, please
open an [issue](https://github.com/crossplane-contrib/provider-kafka/issues).

## Contact

Please reach us out in [slack](https://slack.crossplane.io)!

## Governance and Owners

`provider-kafka` is run according to the same [Governance](https://github.com/crossplane/crossplane/blob/master/GOVERNANCE.md)
and [Ownership](OWNERS.md) structure as the core Crossplane project.

## Code of Conduct

`provider-kafka` adheres to the same [Code of Conduct](https://github.com/crossplane/crossplane/blob/master/CODE_OF_CONDUCT.md)
as the core Crossplane project.

It also adheres to the [Crossplane AI Policy](https://github.com/crossplane/crossplane/blob/main/AI_POLICY.md).

## Licensing

`provider-kafka` is under the Apache 2.0 [license](LICENSE).
